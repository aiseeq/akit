package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
	transcriptwaits "github.com/aiseeq/akit/transcript/waits"
	"github.com/aiseeq/akit/transcriptdb"
)

// --wait and --wait-all through the database parse the stored lines of each transcript with the reader of the file
// path, so both paths see the same events.

const (
	// dbWaitStreams bounds the transcripts read from the server at once: it takes few queries at a time, and other
	// callers need them too.
	dbWaitStreams = 4
	// dbWaitAttempts is how often a busy server is asked before the call reads files.
	dbWaitAttempts = 5
)

var (
	// dbWaitPause is the wait before the second attempt; each next one waits as much longer.
	dbWaitPause = 500 * time.Millisecond
	// dbWaitStall bounds the wait for the next line of a transcript: the read itself lasts as long as lines come.
	dbWaitStall = dbQueryTimeout
	// dbWaitQuery bounds one attempt of one query: the work of the call between the queries is not counted.
	dbWaitQuery = dbQueryTimeout
)

var errWaitStalled = errors.New("the database sends no lines")

// waitForm tells whether the call measures waits.
func waitForm(opts options) bool { return opts.waitProg != "" || opts.waitAll }

// waitFile is a transcript of the call and the snapshot of its files row the call reads by.
type waitFile struct {
	src  source
	row  transcriptdb.File
	gen  uint64
	part string // why the row does not hold the whole transcript, "" when it does; then its lines are read as Open gives them
	// first is the time of the earliest event, zero when none has a time.
	first time.Time
	// from is the line from which all its commands and outputs are read besides those from waitFrom, 0 when only
	// those are: --wait-all reads from the earliest call before waitFrom that the tracker would match to them.
	from uint64
}

// runWaitDB answers --wait and --wait-all; queued — the answer came from tl run under the machine queue. An error
// means no answer was printed and the caller reads the files.
func runWaitDB(ctx context.Context, c *chClient, opts options, e env, stdout, stderr io.Writer) (code int, queued bool, err error) {
	f, err := newFilter(opts)
	if err != nil {
		return 0, false, err
	}
	d := &dbPath{c: c, ctx: ctx, opts: opts, e: e, f: f, trace: e.dbTrace, waitStderr: stderr, waitDirtySeen: make(map[string]bool)}
	sources, err := d.waitSources()
	if err != nil {
		return 0, false, err
	}
	start := time.Now()
	files, err := d.waitSnapshot(sources)
	if err != nil {
		return 0, false, err
	}
	d.tracef("wait snapshot", start, len(files))
	if err := d.validateWaitDirty(files, true); err != nil {
		return 0, false, err
	}
	stored, rest, queued := d.waitFast(files, func(size int64) (queued bool) {
		code, queued = d.waitAdmit(size, nil, stdout, stderr)
		return queued
	})
	if queued {
		return code, true, nil
	}
	start = time.Now()
	selected, scanned, err := d.waitSelect(rest)
	if err != nil {
		return 0, false, err
	}
	d.tracef("wait select", start, len(selected))
	if waitScanSize(rest) < heavyThreshold {
		if code, queued, err = d.waitAdmitRead(rest, selected, scanned, stdout, stderr); err != nil || queued {
			return code, queued, err
		}
	}
	if err := d.validateWaitDirty(files, false); err != nil {
		return 0, false, err
	}
	start = time.Now()
	res, err := d.waitRead(selected)
	if err != nil {
		return 0, false, err
	}
	d.tracef("wait read", start, len(selected))
	res.waits = append(res.waits, stored.waits...)
	res.waitRows = append(res.waitRows, stored.waitRows...)
	if err := d.waitUnchanged(files); err != nil {
		return 0, false, err
	}
	if d.e.backend == backendDBOnly {
		for i := range files {
			if err := d.warnDBOnlyDirty(files[i].row, files[i].src.ID); err != nil {
				return 0, false, err
			}
		}
	}
	return reportWaitOutput(res, sources, opts, stdout, stderr), false, nil
}

// waitAdmit is admitRead of size bytes; an error of the queue is the answer of the call.
func (d *dbPath) waitAdmit(size int64, env map[string]string, stdout, stderr io.Writer) (code int, queued bool) {
	code, queued, err := admitRead(func() int64 { return size }, env, d.opts.originalArgs, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "tl: %v\n", err)
	}
	return code, queued
}

// waitAdmitRead admits the lines of selected with the scanned bytes it took to select them; the call run under the
// queue gets the selection.
func (d *dbPath) waitAdmitRead(files, selected []waitFile, scanned int64, stdout, stderr io.Writer) (code int, queued bool, err error) {
	size := scanned + waitReadSize(selected)
	_, underQueue := os.LookupEnv("GRAFT_THREADS")
	if size < heavyThreshold || underQueue || !d.waitNarrows() {
		code, queued = d.waitAdmit(size, nil, stdout, stderr)
		return code, queued, nil
	}
	path, err := d.writeWaitSelection(files, selected)
	if err != nil {
		return 0, false, err
	}
	code, queued = d.waitAdmit(size, map[string]string{waitSelectionEnv: path}, stdout, stderr)
	if err := os.Remove(path); err != nil {
		fmt.Fprintf(stderr, "tl: selection for the queue: %v\n", err)
	}
	return code, queued, nil
}

// validateWaitDirty checks the dirty snapshots of db-only: before the heavy queue those with no loaded lines, which
// are refused at once; after it the rest, which answer up to their loaded lines.
func (d *dbPath) validateWaitDirty(files []waitFile, beforeQueue bool) error {
	if d.e.backend != backendDBOnly {
		return nil
	}
	for i := range files {
		row := files[i].row
		if row.Dirty == 0 || row.DirtyWithoutLines() != beforeQueue {
			continue
		}
		if err := d.validateDBOnlySelectedSnapshot(row); err != nil {
			return err
		}
	}
	return nil
}

func waitReadSize(files []waitFile) int64 {
	var size int64
	for i := range files {
		size += int64(files[i].row.Ingested)
	}
	return size
}

// waitScanSize is how much waitSelect may read: the stored lines of the rollouts. A call that does not narrow reads them
// all.
func waitScanSize(files []waitFile) int64 {
	var rollouts []waitFile
	for i := range files {
		if waitrec.IsRollout(files[i].src.Path) {
			rollouts = append(rollouts, files[i])
		}
	}
	return waitReadSize(rollouts)
}

// waitSources are the transcripts the file path would choose: with --all, those on disk modified in the window.
func (d *dbPath) waitSources() ([]source, error) {
	var sources []source
	load := func() error {
		return whileBusy(d.ctx, func() error {
			return d.inTime(func() (err error) {
				if err = d.loadFiles(); err == nil {
					sources, err = d.resolve()
				}
				return err
			})
		})
	}
	if !d.opts.all {
		err := load()
		return sources, err
	}
	since := d.opts.since
	if since.IsZero() {
		since = d.e.now.Add(-sinceDefault)
	}
	// The stored mtime is rounded down; the one on disk decides, as it does for the files.
	given := d.opts.since
	d.opts.since = since.Add(-time.Second)
	err := load()
	d.opts.since = given
	if err != nil {
		return nil, err
	}
	kept := make([]source, 0, len(sources))
	for _, src := range sources {
		// the name of a rollout tells its start
		if transcript.StartsAfter(src.Path, strings.NewReader(""), d.opts.until) {
			continue
		}
		info, err := os.Stat(src.Path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("transcript %s: %w", src.Path, err)
		}
		if !info.ModTime().Before(since) {
			kept = append(kept, src)
		}
	}
	return kept, nil
}

// waitSnapshot takes the files rows the call reads by. A transcript the database holds in part is read as Open gives
// it, the part on disk from disk: a piece being sent, or a last line the writer has not ended, does not hold up the call.
func (d *dbPath) waitSnapshot(sources []source) ([]waitFile, error) {
	files := make([]waitFile, len(sources))
	ids := make([]uint64, len(sources))
	for i, src := range sources {
		f := d.files[src.Path]
		if f == nil {
			return nil, fmt.Errorf("transcript %s is not in the database", src.Path)
		}
		files[i].src, ids[i] = src, f.id
	}
	if len(files) == 0 {
		return nil, nil
	}
	rows, err := d.waitRows("wait-files", ids)
	if err != nil {
		return nil, err
	}
	for i := range files {
		row, ok := rows[ids[i]]
		if !ok {
			return nil, fmt.Errorf("transcript %s is no longer in the database", files[i].src.Path)
		}
		row.src, row.row.Path = files[i].src, files[i].src.Path
		files[i] = row
		if row.part != "" {
			d.waitTellRaw(row.src.Path, "loaded in part ("+row.part+")")
		}
	}
	return files, nil
}

// waitRows are the newest files rows of the ids.
func (d *dbPath) waitRows(name string, ids []uint64) (map[uint64]waitFile, error) {
	answer, err := d.waitQuery(chQuery{Name: name, SQL: "SELECT file_id, lines, ev_lines, ingested, size, dirty, gen, toUnixTimestamp64Milli(first_ts) FROM files FINAL WHERE file_id IN {files:Array(UInt64)}",
		Params: map[string]string{"files": chUints(ids)}})
	if err != nil {
		return nil, err
	}
	rows := make(map[uint64]waitFile, len(answer))
	for _, row := range answer {
		if len(row) != 8 {
			return nil, fmt.Errorf("%s: %d fields in a row, want 8", name, len(row))
		}
		p := fields{row: row}
		lines, evLines := p.uint(1), p.uint(2)
		w := waitFile{row: newTranscriptDBFile(p.uint(0), "", "", "", "", "", int(lines), int(evLines), uint8(p.uint(5)), p.uint(3), p.uint(4)), gen: p.uint(6)}
		if first := p.uint(7); first != 0 {
			w.first = time.UnixMilli(int64(first))
		}
		if p.err != nil {
			return nil, fmt.Errorf("%s: %w", name, p.err)
		}
		if w.row.NeedsDiskRead() || evLines != lines {
			w.part = fmt.Sprintf("dirty=%d, ingested=%d, size=%d, lines=%d, ev_lines=%d", w.row.Dirty, w.row.Ingested, w.row.Size, lines, evLines)
		}
		rows[w.row.ID] = w
	}
	return rows, nil
}

// waitUnchanged checks that no transcript was rewritten while the call read: the lines of two generations would mix,
// and a transcript left out of the reading could have got other commands.
func (d *dbPath) waitUnchanged(files []waitFile) error {
	if len(files) == 0 {
		return nil
	}
	ids := make([]uint64, len(files))
	for i := range files {
		ids[i] = files[i].row.ID
	}
	rows, err := d.waitRows("wait-check", ids)
	if err != nil {
		return err
	}
	for i := range files {
		now, ok := rows[files[i].row.ID]
		if !ok || now.gen != files[i].gen {
			return fmt.Errorf("transcript %s was loaded anew during the read", files[i].src.Path)
		}
	}
	return nil
}

// waitQuery is query that asks a busy server again.
func (d *dbPath) waitQuery(q chQuery) ([][]string, error) {
	if d.waitQueryTest != nil {
		return d.waitQueryTest(q)
	}
	return d.waitQueryIn(d.ctx, q)
}

func (d *dbPath) waitQueryIn(ctx context.Context, q chQuery) (rows [][]string, err error) {
	err = whileBusy(ctx, func() (err error) {
		ctx, cancel := context.WithTimeout(ctx, dbWaitQuery)
		defer cancel()
		rows, err = d.queryIn(ctx, q)
		return err
	})
	return rows, err
}

// inTime runs the queries of ask within dbWaitQuery.
func (d *dbPath) inTime(ask func() error) error {
	base := d.ctx
	ctx, cancel := context.WithTimeout(base, dbWaitQuery)
	defer cancel()
	d.ctx = ctx
	defer func() { d.ctx = base }()
	return ask()
}

func whileBusy(ctx context.Context, ask func() error) error {
	for attempt := 1; ; attempt++ {
		err := ask()
		var server *chServerError
		if err == nil || attempt == dbWaitAttempts || !errors.As(err, &server) || !server.Busy() {
			return err
		}
		if pauseErr := waitPause(ctx, attempt); pauseErr != nil {
			return errors.Join(err, pauseErr)
		}
	}
}

func waitPause(ctx context.Context, attempt int) error {
	timer := time.NewTimer(time.Duration(attempt) * dbWaitPause)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the database: %w", context.Cause(ctx))
	}
}

// waitNarrows tells whether the call reads only the transcripts of the program. It reads all of them for --wait-all,
// for named sessions and for a window that events may not hold whole (no --since, or before the retention).
func (d *dbPath) waitNarrows() bool {
	return d.opts.waitProg != "" && d.opts.all && !d.opts.since.Before(transcript.EventRetentionBoundary(d.e.now))
}

// waitSelect leaves out the transcripts where no command of the window runs the program of --wait, so their lines
// hold no wait of it. The command is parsed as the tracker parses it: a name put together by quotes or escapes has no
// PROG in the text. The commands are the ones the parser of the loader stored in events: after a change of how the
// transcript package finds commands, events have to be loaded anew, or a transcript whose commands only the new
// parser finds is left out. scanned is how many stored bytes the server searched.
func (d *dbPath) waitSelect(files []waitFile) (selected []waitFile, scanned int64, err error) {
	if d.waitReadAll || !d.waitNarrows() {
		return files, 0, nil
	}
	given, err := d.readWaitSelection()
	if err != nil {
		return nil, 0, err
	}
	matched := make(map[uint64]bool)
	var ask []waitFile
	for i := range files {
		switch known, runs := given.tells(files[i], d.opts); {
		case files[i].part != "": // its events may lack commands
			matched[files[i].row.ID] = true
		case !known:
			ask = append(ask, files[i])
		case runs:
			matched[files[i].row.ID] = true
		}
	}
	if len(ask) > 0 {
		found, n, err := d.waitAsk(ask)
		if err != nil {
			return nil, 0, err
		}
		maps.Copy(matched, found)
		scanned = n
	}
	for i := range files {
		if matched[files[i].row.ID] {
			selected = append(selected, files[i])
		}
	}
	return selected, scanned, nil
}

// waitAsk finds by the database which of the transcripts run the program.
func (d *dbPath) waitAsk(files []waitFile) (matched map[uint64]bool, scanned int64, err error) {
	called, err := d.waitCommands(files)
	if err != nil {
		return nil, 0, err
	}
	matched = d.waitMatched(called)
	// The completion of a Codex command replaces the text of its call with the command that ran.
	var rollouts []waitFile
	for i := range files {
		if !matched[files[i].row.ID] && waitrec.IsRollout(files[i].src.Path) {
			rollouts = append(rollouts, files[i])
			scanned += int64(files[i].row.Ingested)
		}
	}
	if len(rollouts) > 0 {
		ran, err := d.waitCompletions(rollouts)
		if err != nil {
			return nil, 0, err
		}
		// Most completions repeat their call, which is parsed already.
		for id, texts := range ran {
			parsed := make(map[string]bool, len(called[id]))
			for _, text := range called[id] {
				parsed[text] = true
			}
			ran[id] = slices.DeleteFunc(texts, func(text string) bool { return parsed[text] })
		}
		maps.Copy(matched, d.waitMatched(ran))
	}
	return matched, scanned, nil
}

// waitCommands are the commands of the calls in the window, by file; "" is a call whose command the events lack.
func (d *dbPath) waitCommands(files []waitFile) (map[uint64][]string, error) {
	ids, eventLines := waitIDsAndEventLines(files)
	params := map[string]string{"files": chUints(ids), "tools": chStrings(transcriptwaits.CommandTools()), "since": chTime(d.opts.since)}
	sql := "SELECT DISTINCT file_id, text FROM events WHERE role = 'cmd' AND file_id IN {files:Array(UInt64)} AND who IN {tools:Array(String)} AND ts >= {since:DateTime64(3, 'UTC')}"
	if d.e.backend == backendDBOnly {
		params["event_lines"] = chUints(eventLines)
		sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {event_lines:Array(UInt64)}, toUInt64(0))"
	}
	if !d.opts.until.IsZero() {
		params["until"] = chTime(d.opts.until)
		sql += " AND ts <= {until:DateTime64(3, 'UTC')}"
	}
	return d.waitTexts(chQuery{Name: "wait-commands", SQL: sql, Params: params})
}

// waitCompletions are the commands of the Codex completions, by file; "" is a completion the server does not decode:
// not valid to its JSON parser, or with ASCII letters escaped, where the marker of a completion may be hidden.
func (d *dbPath) waitCompletions(files []waitFile) (map[uint64][]string, error) {
	ids, lines := waitIDsAndLines(files)
	params := map[string]string{"files": chUints(ids)}
	if d.e.backend == backendDBOnly {
		params["lines"] = chUints(lines)
	}
	sql := `SELECT DISTINCT file_id, if(position(raw, '"CommandExecution"') > 0, JSONExtractString(raw, 'payload', 'item', 'command', -1), '') ` +
		`FROM raw WHERE file_id IN {files:Array(UInt64)}`
	if d.e.backend == backendDBOnly {
		sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0))"
	}
	sql += ` AND (position(raw, '"CommandExecution"') > 0 OR match(raw, '\\\\u00[4-7][0-9a-fA-F]'))`
	q := chQuery{Name: "wait-completions", SQL: sql, Params: params, Settings: rawSettings}
	return d.waitTexts(q)
}

func waitIDsAndLines(files []waitFile) ([]uint64, []uint64) {
	ids, lines := make([]uint64, len(files)), make([]uint64, len(files))
	for i := range files {
		file := &files[i]
		ids[i], lines[i] = file.row.ID, uint64(file.row.Lines)
	}
	return ids, lines
}

func waitIDsAndEventLines(files []waitFile) ([]uint64, []uint64) {
	ids, eventLines := make([]uint64, len(files)), make([]uint64, len(files))
	for i := range files {
		file := &files[i]
		ids[i], eventLines[i] = file.row.ID, uint64(file.row.EvLines)
	}
	return ids, eventLines
}

func (d *dbPath) waitTexts(q chQuery) (map[uint64][]string, error) {
	rows, err := d.waitQuery(q)
	if err != nil {
		return nil, err
	}
	texts := make(map[uint64][]string)
	for _, row := range rows {
		if len(row) != 2 {
			return nil, fmt.Errorf("%s: %d fields in a row, want 2", q.Name, len(row))
		}
		id, err := strconv.ParseUint(row[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: file id %q: %w", q.Name, row[0], err)
		}
		texts[id] = append(texts[id], row[1])
	}
	return texts, nil
}

// waitMatched are the files where a command runs the program of --wait or is unknown.
func (d *dbPath) waitMatched(texts map[uint64][]string) map[uint64]bool {
	ids := slices.Sorted(maps.Keys(texts))
	found := make([]bool, len(ids))
	parallel(len(ids), lightThreads, func(i int) {
		found[i] = slices.ContainsFunc(texts[ids[i]], func(text string) bool {
			return text == "" || mayRunProgram(text, d.opts.waitProg) && matchedWaitCommand(text, d.opts.waitProg, d.opts.waitSub)
		})
	})
	matched := make(map[uint64]bool)
	for i, id := range ids {
		if found[i] {
			matched[id] = true
		}
	}
	return matched
}

var (
	// plainProgram is a name without characters that mean something to a shell.
	plainProgram = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	// charCode is an escape that spells a character by its code.
	charCode = regexp.MustCompile(`\\[xuU0-7]`)
	// nameParts takes out what may stand between the parts of one name.
	nameParts = strings.NewReplacer("'", "", `"`, "", `\`, "", "$", "", "\n", "", "\r", "", "\x00", "")
)

// mayRunProgram is false only for a text that matchedWaitCommand refuses: a name there is a piece of the text without
// its quotes and escapes, or is spelled by codes or braces. It saves the parse of most commands.
func mayRunProgram(text, prog string) bool {
	if strings.Contains(text, prog) || !plainProgram.MatchString(prog) {
		return true
	}
	bare := nameParts.Replace(text)
	return strings.Contains(bare, prog) || strings.Contains(text, `\`) && charCode.MatchString(text) || bracesMayMake(text, prog)
}

// bracesMayMake is false only for a text whose braces make no such name: their first word, or what follows the last
// slash of it, is a part of the name.
func bracesMayMake(text, prog string) bool {
	for {
		_, rest, ok := strings.Cut(text, "{")
		if !ok {
			return false
		}
		if firstWordMayBegin(rest, prog) {
			return true
		}
		text = rest
	}
}

// firstWordMayBegin is bracesMayMake for braces open before text. The word ends at a comma or a blank outside quotes
// and inner braces.
func firstWordMayBegin(text, prog string) bool {
	var quotes quoting
	depth := 0
	for i := range len(text) {
		plain := quotes.plain()
		switch text[i] {
		case ' ', '\t':
			if plain {
				return false
			}
		case '{':
			if i > 0 && text[i-1] == '$' {
				return true
			}
			if plain {
				depth++
			}
		case '}':
			if strings.Contains(text[:i], "..") {
				return true
			}
			if plain {
				depth = max(0, depth-1)
			}
		case ',':
			if commaMayMake(text[:i], prog) {
				return true
			}
			if plain && depth == 0 {
				return false
			}
		}
		quotes.next(text[i])
	}
	return quotes.single || quotes.double
}

// quoting is what the characters so far make of the next one.
type quoting struct{ single, double, escaped bool }

func (q quoting) plain() bool { return !q.single && !q.double && !q.escaped }

func (q *quoting) next(c byte) {
	switch plain := q.plain(); c {
	case '\'':
		q.single = !q.single && plain
	case '"':
		q.double = q.double && q.escaped || !q.double && plain
	}
	q.escaped = c == '\\' && !q.escaped && !q.single
}

// commaMayMake tells whether the word a comma ends after text may be a part of prog.
func commaMayMake(text, prog string) bool {
	start := strings.LastIndexFunc(text, func(r rune) bool {
		return !strings.ContainsRune("_.-", r) && !unicode.IsLetter(r) && !unicode.IsDigit(r) && nameParts.Replace(string(r)) != ""
	})
	return (start < 0 || strings.ContainsRune("/,{}", rune(text[start]))) && strings.Contains(prog, nameParts.Replace(text[start+1:]))
}

// waitSelectionEnv names the file with the selection of a call that went to the machine queue.
const waitSelectionEnv = "TL_WAIT_SELECTION"

// waitSelection is what a call knows of its transcripts by file id: the one run under the queue, maybe hours later,
// does not search them again.
type waitSelection struct {
	DB, Prog, Sub string
	Since, Until  time.Time
	Runs          map[uint64]bool
	Searched      map[uint64]waitState
}

// waitState tells the stored events of a transcript from those it gets later.
type waitState struct {
	Gen   uint64
	Lines uint32
}

func (d *dbPath) writeWaitSelection(files, selected []waitFile) (path string, err error) {
	s := waitSelection{DB: d.c.DB(), Prog: d.opts.waitProg, Sub: d.opts.waitSub, Since: d.opts.since, Until: d.opts.until,
		Runs: map[uint64]bool{}, Searched: map[uint64]waitState{}}
	for i := range selected {
		s.Runs[selected[i].row.ID] = true
	}
	for i := range files {
		s.Searched[files[i].row.ID] = waitState{files[i].gen, files[i].row.Lines}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("selection for the queue: %w", err)
	}
	f, err := os.CreateTemp("", "tl-wait-selection-*.json")
	if err != nil {
		return "", fmt.Errorf("selection for the queue: %w", err)
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("selection for the queue: %w", errors.Join(err, os.Remove(f.Name())))
	}
	return f.Name(), nil
}

// readWaitSelection is the selection the call was given, empty without one. One made for another program or database
// is an error: what it leaves out says nothing here.
func (d *dbPath) readWaitSelection() (s waitSelection, err error) {
	path := os.Getenv(waitSelectionEnv)
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		return s, fmt.Errorf("selection of the call: %w", err)
	}
	if s.DB != d.c.DB() || s.Prog != d.opts.waitProg || s.Sub != d.opts.waitSub {
		return s, fmt.Errorf("selection of the call: %s is for %q of database %q, the call for %q of %q", path, strings.TrimSpace(s.Prog+" "+s.Sub), s.DB,
			strings.TrimSpace(d.opts.waitProg+" "+d.opts.waitSub), d.c.DB())
	}
	return s, nil
}

// tells whether the selection knows the transcript and whether it may run the program. One left out stays so while it
// has no new lines and the window has no time that was not searched.
func (s *waitSelection) tells(f waitFile, opts options) (known, runs bool) {
	if s.Runs[f.row.ID] {
		return true, true
	}
	if opts.since.Before(s.Since) || !s.Until.IsZero() && (opts.until.IsZero() || opts.until.After(s.Until)) {
		return false, false
	}
	state, ok := s.Searched[f.row.ID]
	return ok && state == waitState{f.gen, f.row.Lines}, false
}

// parallel calls do(0) … do(n-1) on up to workers goroutines.
func parallel(n, workers int, do func(int)) {
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(n, workers) {
		wg.Go(func() {
			for i := range jobs {
				do(i)
			}
		})
	}
	for i := range n {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

// waitRead is what the trackers find in the transcripts; the first that does not read ends the call.
func (d *dbPath) waitRead(files []waitFile) (result, error) {
	ctx, cancel := context.WithCancelCause(d.ctx)
	defer cancel(nil)
	type found struct {
		waits []time.Duration
		rows  []waitSample
	}
	results := make([]found, len(files))
	parallel(len(files), min(dbWaitStreams, scanWorkerCount()), func(i int) {
		if ctx.Err() != nil {
			return
		}
		events, err := d.waitEvents(ctx, files[i])
		if err != nil {
			cancel(fmt.Errorf("read %s: %w", files[i].src.Path, err))
			return
		}
		results[i].waits, results[i].rows = d.f.trackWaits(events, newWaitTracker(d.opts))
	})
	if ctx.Err() != nil {
		return result{}, context.Cause(ctx)
	}
	var res result
	for i := range results {
		res.waits = append(res.waits, results[i].waits...)
		res.waitRows = append(res.waitRows, results[i].rows...)
	}
	return res, nil
}

// waitEvents are the wait events of a transcript from its stored lines; none when it begins after --until, as the
// file path does not read such a transcript.
func (d *dbPath) waitEvents(ctx context.Context, f waitFile) ([]cachedWaitEvent, error) {
	var events []cachedWaitEvent
	err := whileBusy(ctx, func() error {
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		stall := time.AfterFunc(dbWaitStall, func() { cancel(errWaitStalled) })
		defer stall.Stop()
		lines, err := d.openWaitTranscript(ctx, f)
		if err == nil {
			defer lines.Close()
			head := &headLines{}
			if !d.opts.until.IsZero() {
				head.left = transcript.SourceStartLines
			}
			events, err = readWaitEventsFrom(f.src.Path, io.TeeReader(&stallReader{r: lines, timer: stall}, head))
			if err == nil && d.opts.all && transcript.StartsAfter(f.src.Path, &head.text, d.opts.until) {
				events = nil
			}
		}
		return err
	})
	return events, err
}

// openWaitTranscript chooses the stored raw for db-only even when a dirty row says that a later batch may not be
// complete. The stored line boundary is authoritative; disk is used only by the ordinary db backend.
func (d *dbPath) openWaitTranscript(ctx context.Context, f waitFile) (io.ReadCloser, error) {
	if d.e.backend == backendDBOnly && f.row.Dirty != 0 {
		return d.c.OpenLoaded(ctx, f.row)
	}
	if f.part != "" && d.e.backend == backendDBOnly && f.row.NeedsDiskRead() {
		return nil, fmt.Errorf("transcript is loaded in part (%s)", f.part)
	}
	if f.part != "" {
		return d.c.Open(ctx, f.row)
	}
	return d.c.OpenLoaded(ctx, f.row)
}

// stallReader keeps the timer to the time a read waits for the server.
type stallReader struct {
	r     io.Reader
	timer *time.Timer
}

func (s *stallReader) Read(p []byte) (int, error) {
	s.timer.Reset(dbWaitStall)
	n, err := s.r.Read(p)
	s.timer.Stop()
	return n, err
}

// headLines keeps the first lines written to it.
type headLines struct {
	left int
	text bytes.Buffer
}

func (h *headLines) Write(p []byte) (int, error) {
	for rest := p; h.left > 0 && len(rest) > 0; {
		line := rest
		if end := bytes.IndexByte(rest, '\n'); end >= 0 {
			line = rest[:end+1]
			h.left--
		}
		h.text.Write(line)
		rest = rest[len(line):]
	}
	return len(p), nil
}
