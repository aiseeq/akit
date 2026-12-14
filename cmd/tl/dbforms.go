package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiseeq/akit/transcript"
)

// worktime reads the times of the key events and of the activity of the matched files from events. The key is
// matched by the server as --grep is, so both queries answer with times only.
func (d *dbPath) worktime(sources []source, stdout, stderr io.Writer) (int, error) {
	activeSources, activities, ids, byID, err := d.worktimeSources(sources)
	if err != nil {
		return 0, err
	}
	keys, err := d.worktimeRows(ids, byID, true)
	if err != nil {
		return 0, err
	}
	matched := matchedWorktimeKeys(activities, keys)
	if err := d.loadWorktimeParentKeys(activeSources, activities, matched); err != nil {
		return 0, err
	}
	allIDs := d.worktimeActivityIDs(activeSources, activities, matched, byID, stderr)
	activity, err := d.worktimeRows(allIDs, byID, false)
	if err != nil {
		return 0, err
	}
	for path, times := range activity {
		a := activities[path]
		a.events, a.loaded = times, true
		activities[path] = a
	}
	windows := matchedParentWindows(activities, matched, d.opts.keyGap)
	since := d.opts.since
	if since.IsZero() {
		since = d.e.now.Add(-sinceDefault)
	}
	until := d.opts.until
	if until.IsZero() {
		until = time.Date(maxWorktimeYear, time.December, 31, 23, 59, 59, 999999999, time.Local)
	}
	intervals, has := worktimeIntervals(activities, windows, d.opts.gap, d.opts.keyGap, interval{since, until})
	return writeWorktimeOutput(intervals, has, stdout), nil
}

func (d *dbPath) worktimeSources(sources []source) ([]source, map[string]sourceActivity, []uint64, map[uint64]source, error) {
	activeSources := make([]source, 0, len(sources))
	for _, src := range sources {
		// The database can retain an ingested subagent after its transcript is
		// deleted. The file-backed source scan cannot see that child either.
		if parentTranscriptPath(src) != "" {
			if _, err := os.Stat(src.Path); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, nil, nil, nil, fmt.Errorf("stat subagent transcript %s: %w", src.Path, err)
			}
		}
		activeSources = append(activeSources, src)
	}
	activities := make(map[string]sourceActivity, len(activeSources))
	ids := make([]uint64, 0, len(activeSources))
	byID := make(map[uint64]source)
	for _, src := range activeSources {
		f := d.files[src.Path]
		if f == nil {
			continue
		}
		ids = append(ids, f.id)
		byID[f.id] = src
		activities[src.Path] = sourceActivity{src: src, parentPath: parentTranscriptPath(src)}
	}
	return activeSources, activities, ids, byID, nil
}

func matchedWorktimeKeys(activities map[string]sourceActivity, keys map[string][]time.Time) map[string]bool {
	matched := map[string]bool{}
	for path, times := range keys {
		a := activities[path]
		a.keyTimes = times
		activities[path] = a
		matched[path] = len(times) > 0
	}
	return matched
}

func (d *dbPath) loadWorktimeParentKeys(activeSources []source, activities map[string]sourceActivity,
	matched map[string]bool) error {
	// A sub-agent's parent is resolved from files FINAL, including a parent whose transcript was removed.
	var missing []string
	for _, src := range activeSources {
		parent := parentTranscriptPath(src)
		if parent != "" && d.files[parent] == nil {
			missing = append(missing, parent)
		}
	}
	if len(missing) > 0 {
		uniquePaths := make(map[string]struct{}, len(missing))
		for _, path := range missing {
			uniquePaths[path] = struct{}{}
		}
		paths := make([]string, 0, len(uniquePaths))
		for path := range uniquePaths {
			paths = append(paths, path)
		}
		rows, err := d.query(chQuery{Name: "worktime-parent-files", SQL: "SELECT file_id, path, session, lines, ev_lines, dirty, ingested, size FROM files FINAL WHERE path IN {paths:Array(String)}", Params: map[string]string{"paths": chStrings(paths)}})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if len(row) != 8 {
				return fmt.Errorf("worktime parent files: got %d fields, want 8", len(row))
			}
			p := fields{row: row}
			parent := &dbFile{id: p.uint(0), path: row[1], session: row[2], lines: p.int(3), evLines: p.int(4),
				dirty: p.int(5), ingested: p.uint(6), size: p.uint(7)}
			if p.err != nil {
				return fmt.Errorf("worktime parent files: %w", p.err)
			}
			d.files[row[1]] = parent
			if d.filesByID == nil {
				d.filesByID = make(map[uint64]*dbFile)
			}
			d.filesByID[parent.id] = parent
		}
	}
	for _, src := range activeSources {
		a := activities[src.Path]
		if a.parentPath == "" || len(a.keyTimes) == 0 {
			continue
		}
		if parent := d.files[a.parentPath]; parent != nil {
			ps := source{Path: parent.path, ID: parent.session}
			if _, ok := activities[parent.path]; !ok {
				activities[parent.path] = sourceActivity{src: ps, parentPath: ""}
			}
			if len(activities[parent.path].keyTimes) == 0 {
				pt, e := d.worktimeRows([]uint64{parent.id}, map[uint64]source{parent.id: ps}, true)
				if e != nil {
					return e
				}
				pa := activities[parent.path]
				pa.keyTimes = pt[parent.path]
				activities[parent.path] = pa
				matched[parent.path] = len(pa.keyTimes) > 0
			}
		}
	}
	return nil
}

func (d *dbPath) worktimeActivityIDs(activeSources []source, activities map[string]sourceActivity,
	matched map[string]bool, byID map[uint64]source, stderr io.Writer) []uint64 {
	allIDs := make([]uint64, 0, len(activeSources))
	activityIDs := map[uint64]bool{}
	addActivityID := func(id uint64) {
		if !activityIDs[id] {
			activityIDs[id] = true
			allIDs = append(allIDs, id)
		}
	}
	for _, src := range activeSources {
		a := activities[src.Path]
		if len(a.keyTimes) == 0 && !matched[a.parentPath] {
			continue
		}
		if f := d.files[src.Path]; f != nil {
			addActivityID(f.id)
		}
		if a.parentPath != "" {
			if p := d.files[a.parentPath]; p != nil {
				addActivityID(p.id)
				byID[p.id] = source{Path: p.path, ID: p.session}
			}
		}
	}
	warned := map[string]bool{}
	for _, src := range activeSources {
		parent := activities[src.Path].parentPath
		if parent != "" && d.files[parent] == nil && len(activities[src.Path].keyTimes) > 0 && !warned[parent] {
			warned[parent] = true
			fmt.Fprintf(stderr, "tl: warning: parent transcript %s is missing; subagent uses its own key window\n", parent)
		}
	}
	return allIDs
}

func (d *dbPath) worktimeRows(ids []uint64, byID map[uint64]source, keys bool) (map[string][]time.Time, error) {
	result := map[string][]time.Time{}
	if len(ids) == 0 {
		return result, nil
	}
	for _, id := range ids {
		if src, ok := byID[id]; ok {
			if err := d.checkDBOnlyFile(d.fileSnapshot(id), src.ID); err != nil {
				addDBOnlyRefusal(d.e, err.Error())
				return nil, err
			}
		}
	}
	const parallelQueries = 8
	chunkSize := (len(ids) + parallelQueries - 1) / parallelQueries
	type queryResult struct {
		rows  map[string][]time.Time
		count int
		err   error
	}
	chunks := (len(ids) + chunkSize - 1) / chunkSize
	results := make(chan queryResult, chunks)
	start := time.Now()
	var wg sync.WaitGroup
	for from := 0; from < len(ids); from += chunkSize {
		to := min(from+chunkSize, len(ids))
		wg.Add(1)
		go func(batch []uint64) {
			defer wg.Done()
			rows := map[string][]time.Time{}
			count := 0
			q, err := d.worktimeQuery(batch, keys)
			if err == nil {
				err = d.c.EachTSV(d.ctx, q, func(row []string) error {
					count++
					return appendWorktimeRow(rows, byID, row)
				})
			}
			results <- queryResult{rows: rows, count: count, err: err}
		}(ids[from:to])
	}
	wg.Wait()
	close(results)
	count := 0
	var err error
	for part := range results {
		count += part.count
		if err == nil && part.err != nil {
			err = part.err
		}
		for path, times := range part.rows {
			result[path] = append(result[path], times...)
		}
	}
	if err != nil {
		return nil, err
	}
	for path := range result {
		sort.Slice(result[path], func(i, j int) bool { return result[path][i].Before(result[path][j]) })
	}
	if d.trace != nil {
		d.traceMu.Lock()
		fmt.Fprintf(d.trace, "tl: db worktime %d ms, %d rows, err %v\n", time.Since(start).Milliseconds(), count, err)
		d.traceMu.Unlock()
	}
	return result, nil
}

func (d *dbPath) worktimeQuery(ids []uint64, keys bool) (chQuery, error) {
	roles := worktimeActivityRoleList
	if keys {
		roles = worktimeKeyRoleList
	}
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	params := map[string]string{"files": chUints(ids), "roles": chStrings(names)}
	cond := "file_id IN {files:Array(UInt64)} AND role IN {roles:Array(String)}"
	if lines, ok := d.loadedEventLineParams(ids); ok {
		params["ev_lines"] = chUints(lines)
		cond += " AND line <= transform(file_id, {files:Array(UInt64)}, {ev_lines:Array(UInt64)}, toUInt64(0))"
	}
	if keys {
		keyCond, keyParams, err := worktimeCondition(d.opts.grep)
		if err != nil {
			return chQuery{}, err
		}
		cond += " AND " + keyCond
		maps.Copy(params, keyParams)
	}
	// The times are grouped and sorted in Go; sorting them on the server would only add memory pressure.
	return chQuery{Name: "worktime", SQL: "SELECT file_id, toUnixTimestamp64Milli(ts) FROM events WHERE " + cond, Params: params}, nil
}

// worktimeCondition is the key over the events table: the condition of --grep for the pattern of the key. A key
// without regexp operators stands in hay as one run, so the prefilter takes it whole, with its punctuation.
func worktimeCondition(key string) (string, map[string]string, error) {
	pattern := worktimePattern(key)
	if plainWorktimeKey(key) {
		cond, params := hayCondition(pattern, [][]string{{key}})
		return cond, params, nil
	}
	return grepCondition(pattern)
}

func appendWorktimeRow(result map[string][]time.Time, byID map[uint64]source, row []string) error {
	if len(row) != 2 {
		return fmt.Errorf("worktime: got %d fields, want 2", len(row))
	}
	p := fields{row: row}
	id, ms := p.uint(0), int64(p.uint(1))
	if p.err != nil {
		return p.err
	}
	src, ok := byID[id]
	if !ok || ms == 0 {
		return nil
	}
	result[src.Path] = append(result[src.Path], time.UnixMilli(ms))
	return nil
}

func (d *dbPath) openQuestions(sources []source, stdout, stderr io.Writer) (int, error) {
	ids := make([]uint64, 0, len(sources))
	byID := make(map[uint64]source, len(sources))
	for _, src := range sources {
		if src.ParentID != "" {
			continue
		}
		if f := d.files[src.Path]; f != nil {
			ids = append(ids, f.id)
			byID[f.id] = src
		}
	}
	if len(ids) == 0 {
		return reportOpenQuestions(nil, stdout, stderr), nil
	}
	items, rawPairs, err := d.openQuestionRows(ids)
	if err != nil {
		return 0, err
	}
	parsed, err := d.openQuestionRaw(rawPairs)
	if err != nil {
		return 0, err
	}
	questions, err := d.collectOpenQuestions(sources, byID, items, parsed, stderr)
	if err != nil {
		return 0, err
	}
	return writeDBOpenQuestions(questions, stdout), nil
}

type dbQuestionRowEvent struct {
	id uint64
	ev transcript.Event
}

func (d *dbPath) openQuestionRows(ids []uint64) ([]dbQuestionRowEvent, []string, error) {
	params := map[string]string{"files": chUints(ids), "roles": chStrings([]string{"user", "ask", "agent", "cmd", "out"})}
	sql := "SELECT file_id, line, toUnixTimestamp64Milli(ts), role, who, text, images FROM events WHERE file_id IN {files:Array(UInt64)} AND role IN {roles:Array(String)} AND (role NOT IN ('cmd','out') OR who = 'AskUserQuestion')"
	if lines, ok := d.loadedEventLineParams(ids); ok {
		params["ev_lines"] = chUints(lines)
		sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {ev_lines:Array(UInt64)}, toUInt64(0))"
	}
	rows, err := d.query(chQuery{Name: "open-questions-events", SQL: sql + " ORDER BY file_id, line, seq", Params: params})
	if err != nil {
		return nil, nil, err
	}
	items := make([]dbQuestionRowEvent, 0, len(rows))
	rawPairs := make([]string, 0)
	for _, row := range rows {
		if len(row) != 7 {
			return nil, nil, fmt.Errorf("open-questions: got %d fields, want 7", len(row))
		}
		p := fields{row: row}
		id, line, ms := p.uint(0), p.int(1), int64(p.uint(2))
		if p.err != nil {
			return nil, nil, p.err
		}
		ev, err := openQuestionEvent(row, line, ms)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, dbQuestionRowEvent{id, ev})
		if ev.Role == transcript.User || ev.Role == transcript.Agent || ev.Role == transcript.Ask || ev.Role == transcript.Cmd && ev.Who == "AskUserQuestion" || ev.Role == transcript.Out && ev.Who == "AskUserQuestion" {
			rawPairs = append(rawPairs, fmt.Sprintf("(%d,%d)", id, line))
		}
	}
	return items, rawPairs, nil
}

func (d *dbPath) openQuestionRaw(rawPairs []string) (map[[2]uint64][]transcript.Event, error) {
	parsed := map[[2]uint64][]transcript.Event{}
	if len(rawPairs) > 0 {
		rawRows, e := d.query(chQuery{Name: "open-questions-raw", SQL: "SELECT file_id, line, raw FROM raw WHERE (file_id, line) IN (" + strings.Join(rawPairs, ",") + ") ORDER BY file_id, line", Settings: rawSettings})
		if e != nil {
			return nil, e
		}
		parsers := map[uint64]*transcript.Parser{}
		seen := map[[2]uint64]bool{}
		codexModes := map[uint64][2]bool{}
		for _, row := range rawRows {
			if len(row) != 3 {
				continue
			}
			p := fields{row: row}
			id := p.uint(0)
			if p.err != nil {
				return nil, p.err
			}
			user, agent := transcript.CodexEventMessageKinds(row[2])
			if user || agent {
				mode := codexModes[id]
				mode[0], mode[1] = mode[0] || user, mode[1] || agent
				codexModes[id] = mode
			}
		}
		for id, mode := range codexModes {
			parser := transcript.NewParser()
			parser.SetCodexEventMessages(mode[0], mode[1])
			parsers[id] = parser
		}
		for _, row := range rawRows {
			if len(row) != 3 {
				return nil, fmt.Errorf("open-questions raw: got %d fields, want 3", len(row))
			}
			p := fields{row: row}
			id, line := p.uint(0), p.uint(1)
			if p.err != nil {
				return nil, p.err
			}
			seen[[2]uint64{id, line}] = true
			parser := parsers[id]
			if parser == nil {
				parser = transcript.NewParser()
				parsers[id] = parser
			}
			evs, e := parser.Parse([]byte(row[2]))
			if e != nil {
				return nil, fmt.Errorf("open-questions raw %d:%d: %w", id, line, e)
			}
			for i := range evs {
				ev := &evs[i]
				ev.Line = int(line)
				ev.Time = time.Time{}
				key := [2]uint64{id, line}
				parsed[key] = append(parsed[key], *ev)
			}
		}
		for _, pair := range rawPairs {
			var id, line uint64
			if _, err := fmt.Sscanf(pair, "(%d,%d)", &id, &line); err != nil {
				return nil, fmt.Errorf("open-questions: invalid raw pair %q", pair)
			}
			if !seen[[2]uint64{id, line}] {
				return nil, fmt.Errorf("open-questions: raw row missing for %d:%d", id, line)
			}
		}
	}
	return parsed, nil
}

func (d *dbPath) collectOpenQuestions(sources []source, byID map[uint64]source, items []dbQuestionRowEvent,
	parsed map[[2]uint64][]transcript.Event, stderr io.Writer) ([]openQuestion, error) {
	itemsByID := make(map[uint64][]dbQuestionRowEvent, len(byID))
	for i := range items {
		item := &items[i]
		itemsByID[item.id] = append(itemsByID[item.id], *item)
	}
	var questions []openQuestion
	for _, src := range sources {
		f := d.files[src.Path]
		if f == nil || src.ParentID != "" {
			continue
		}
		var inSource []openQuestion
		blocked := map[string]bool{}
		for i := range itemsByID[f.id] {
			item := &itemsByID[f.id][i]
			ev := item.ev
			ev, err := restoreOpenQuestionEvent(*item, parsed)
			if err != nil {
				return nil, err
			}
			// questionTexts reads Event.Text; Event.Shown would append the [image] marker here.
			collectOpenQuestionEvent(src, ev, &inSource, blocked, stderr)
		}
		questions = append(questions, filterBlockedQuestions(inSource, blocked)...)
	}
	return questions, nil
}

func restoreOpenQuestionEvent(item dbQuestionRowEvent, parsed map[[2]uint64][]transcript.Event) (transcript.Event, error) {
	ev := item.ev
	key := [2]uint64{item.id, uint64(ev.Line)}
	full := parsed[key]
	matched := false
	for i := range full {
		if full[i].Role != ev.Role || full[i].Who != ev.Who {
			continue
		}
		full[i].Line, full[i].Time = ev.Line, ev.Time
		ev = full[i]
		parsed[key] = append(full[:i], full[i+1:]...)
		matched = true
		break
	}
	if !matched && (ev.Role == transcript.User || ev.Role == transcript.Agent || ev.Role == transcript.Ask || ev.Role == transcript.Cmd && ev.Who == "AskUserQuestion" || ev.Role == transcript.Out && ev.Who == "AskUserQuestion") {
		return transcript.Event{}, fmt.Errorf("open-questions: raw event missing for %d:%d", item.id, ev.Line)
	}
	return ev, nil
}

func writeDBOpenQuestions(questions []openQuestion, stdout io.Writer) int {
	sortOpenQuestions(questions)
	for _, q := range questions {
		status, answerAt := "открыт", ""
		if !q.answeredAt.IsZero() {
			status = "закрыт"
			answerAt = " " + q.answeredAt.Local().Format("2006-01-02 15:04:05")
		}
		fmt.Fprintf(stdout, "%s %s%s %s %s\n", q.at.Local().Format("2006-01-02 15:04:05"), status, answerAt, transcript.Short(q.text, 180), q.ref)
	}
	return 0
}

func openQuestionEvent(row []string, line int, ms int64) (transcript.Event, error) {
	images, err := strconv.Atoi(row[6])
	if err != nil {
		return transcript.Event{}, fmt.Errorf("open-questions: invalid image count %q: %w", row[6], err)
	}
	text := trimStoredImageMarkers(row[5], images)
	return transcript.Event{ //nolint:scattered-construction // event columns are read directly; raw parsing supplies the full tool metadata
		Line: line, Time: msToTime(ms), Role: transcript.Role(row[3]), Who: row[4], Text: text, Images: images}, nil
}

func trimStoredImageMarkers(text string, images int) string {
	if images <= 0 {
		return text
	}
	marks := strings.TrimSpace(strings.Repeat("[image] ", images))
	if text == marks {
		return ""
	}
	return strings.TrimSuffix(text, "\n"+marks)
}

func sortOpenQuestions(questions []openQuestion) {
	sort.SliceStable(questions, func(i, j int) bool { return questions[i].at.Before(questions[j].at) })
}
