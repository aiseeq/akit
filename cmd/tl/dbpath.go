package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiseeq/akit/v2/price"
	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// dbQueryTimeout bounds one database call.
const dbQueryTimeout = 60 * time.Second
const dbFileStartBatchSize = 3000

var errLiveSessionNotLoaded = errors.New("live session is not loaded in the database")

// filesTimeout bounds the first query for transcript metadata.
var filesTimeout = 10 * time.Second

// validateDBOnlyDirtyHook observes dirty validation calls in tests.
var validateDBOnlyDirtyHook func()

// rawSettings is the profile of a search in the raw lines: lines of json reach megabytes, and with the default
// block of 65536 rows each thread holds blocks of hundreds of megabytes and the query passes the 2 GiB
// limit; blocks of 1024 rows or 16 MB keep it under 200 MiB.
var rawSettings = url.Values{"max_block_size": {"1024"}, "preferred_block_size_bytes": {"16000000"}}

// dbFile is one transcript's metadata in files FINAL.
type dbFile struct {
	id      uint64
	path    string
	session string
	parent  string
	kind    string
	project string
	cwd     string
	name    string
	desc    string
	agent   transcript.AgentMeta
	mtime   time.Time
	first   time.Time
	// start is when the transcript starts as transcript.SelectSources tells it for --until: zero when unknown or
	// surely not after --until, so the transcript stays. The loader stores it: storedStart, or nothing in the
	// first startLines lines; a row loaded before that has startLines 0.
	start       time.Time
	storedStart time.Time
	startLines  int
	lines       int
	evLines     int
	ingested    uint64
	size        uint64
	loaded      time.Time // when the loader wrote this row
	elFrom      int       // up to this line event_lines lacks the lines of the file
	bad         int       // lines the loader could not parse
	dirty       int       // the loader is still ingesting this transcript
	cutLines    int       // lines stored without the pictures and other files inside them: too long
}

const (
	filesIngestedField   = 16
	filesSizeField       = 17
	filesStartLinesField = 19
	filesElFromField     = 24
	filesCutLinesField   = 25
)

type dbPath struct {
	c            *chClient
	ctx          context.Context
	opts         options
	e            env
	f            *filter
	files        map[string]*dbFile
	filesByID    map[uint64]*dbFile
	tailReads    map[string]*dbOnlyTailRead
	namedSources []source
	// rawLines are the lines --raw matched, read once a call: the queries over the events get them as a table.
	rawLines       *transcriptdb.Table
	unloaded       []string    // ids of the transcripts dropUnloaded left out
	many           bool        // manyEvents of the files of the call
	unlisted       int         // matched events before those the event query gave (listsLast)
	countedFrom    time.Time   // the events before it are not in unlisted: they were not looked at (recentHits)
	list           *storedList // the events of a listing without a limit (listsAll) go here
	trace          traceLog
	waitQueryTest  func(chQuery) ([][]string, error)
	waitReadAll    bool // a failed completion comparison requires the lines, including transcripts the event index missed
	waitStderr     io.Writer
	waitDirtyMu    sync.Mutex
	waitDirtySeen  map[string]bool
	dirtyValidated map[uint64]dirtyValidationResult
}

// traceLog is where TL_DB_TRACE lines go; without w there are none. mu keeps the lines of queries that run at once whole.
type traceLog struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *traceLog) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		fmt.Fprintf(l.w, "tl: db "+format+"\n", args...)
	}
}

type rawRef struct {
	fileID uint64
	line   int
}

type dirtyValidationResult struct {
	err error
}

type dbOnlyTailRead struct {
	events   map[int][]transcript.Event
	present  map[int]bool
	lastLine int
	err      error
}

type physicalLineReader struct {
	r        io.Reader
	bytes    int64
	newlines int
	last     byte
}

func (r *physicalLineReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.bytes += int64(n)
	r.newlines += bytes.Count(p[:n], []byte{'\n'})
	if n != 0 {
		r.last = p[n-1]
	}
	return n, err
}

func (r *physicalLineReader) lines() int {
	lines := r.newlines
	if r.bytes > 0 && r.last != '\n' {
		lines++
	}
	return lines
}

// runDB queries the loader tables. Raw JSON output is written as rows arrive.
func runDB(ctx context.Context, c *chClient, opts options, e env, refs []eventRef, stdout, stderr io.Writer) (int, error) {
	if profilePath := os.Getenv("TL_DB_PPROF"); profilePath != "" {
		profile, err := os.Create(profilePath)
		if err != nil {
			return 0, fmt.Errorf("create database CPU profile: %w", err)
		}
		if err := pprof.StartCPUProfile(profile); err != nil {
			_ = profile.Close()
			return 0, fmt.Errorf("start database CPU profile: %w", err)
		}
		defer func() {
			pprof.StopCPUProfile()
			_ = profile.Close()
		}()
	}
	ctx = withDBTimeout(ctx, dbQueryTimeout)
	d := &dbPath{c: c, ctx: ctx, opts: opts, e: e, trace: traceLog{w: e.dbTrace}, waitStderr: stderr}
	f, err := newFilter(opts)
	if err != nil {
		fmt.Fprintf(stderr, "tl: %v\n", err)
		return exitUsage, nil
	}
	d.f = f
	if err := d.loadFiles(); err != nil {
		return 0, err
	}
	if len(refs) > 0 {
		return d.refs(refs, stdout, stderr)
	}
	start := time.Now()
	sources, err := d.resolve()
	if err != nil {
		if dirtyErr := d.checkDBOnlyDirty(sources); dirtyErr != nil {
			return 0, dirtyErr
		}
		return 0, err
	}
	if err := d.checkDBOnlyDirty(d.namedSources); err != nil {
		return 0, err
	}
	if opts.all && !opts.worktime && !opts.openQuestions {
		sources = d.dropUnloaded(sources, stderr)
	}
	if err := d.checkDBOnlyDirty(sources); err != nil {
		return 0, err
	}
	retentionOpts := dbFormRetentionOptions(opts)
	if dbRetentionExceeded(retentionOpts, sources, d.files, d.e.now) {
		return 0, errors.New("requested data may predate retained events")
	}
	if opts.worktime {
		return d.worktime(sources, stdout, stderr)
	}
	if opts.openQuestions {
		return d.openQuestions(sources, stdout, stderr)
	}
	d.tracef("sources", start, len(sources))
	return d.listing(sources, stdout, stderr)
}

// listing prints the events of the sources in the form of the call.
func (d *dbPath) listing(sources []source, stdout, stderr io.Writer) (code int, err error) {
	start := time.Now()
	res, err := d.result(sources)
	if d.list != nil {
		defer func() { err = errors.Join(err, d.list.texts.close()) }()
	}
	if err != nil {
		return 0, err
	}
	d.tracef("result", start, res.found())
	start = time.Now()
	defer d.tracef("report", start, res.found())
	if d.opts.json {
		return d.reportJSON(res, stdout, stderr)
	}
	if d.opts.usage {
		return reportUsage(res, sources, d.opts, d.e, stdout), nil
	}
	return report(res, d.opts, d.e, stdout)
}

// reportJSON prints the lines of the shown events. stdout is for programs, so what the summary of the listing says of the
// events left out goes to stderr.
func (d *dbPath) reportJSON(res result, stdout, stderr io.Writer) (int, error) {
	if note := strings.TrimPrefix(res.earlier(res.shown(d.opts))+res.raw.notes()+res.raw.problem(), "; "); note != "" {
		fmt.Fprintln(stderr, "tl: "+note)
	}
	return d.writeRawJSON(rawRefsForHits(res.shownHits(d.opts), d.files), stdout, stderr)
}

func dbFormRetentionOptions(opts options) options {
	if opts.worktime {
		opts.roles = worktimeActivityRoles
	} else if opts.openQuestions {
		opts.roles = roleSet(transcript.Agent, transcript.Cmd, transcript.Out)
	}
	return opts
}

func roleSet(roles ...transcript.Role) map[transcript.Role]bool {
	set := make(map[transcript.Role]bool, len(roles))
	for _, role := range roles {
		set[role] = true
	}
	return set
}

func dbRetentionExceeded(opts options, sources []source, files map[string]*dbFile, now time.Time) bool {
	cutoff := transcript.EventRetentionBoundary(now)
	if !opts.since.IsZero() && opts.since.Before(cutoff) && (opts.codex || opts.codexExt || !rolesKeptForever(opts, "claude")) {
		return true
	}
	for _, src := range sources {
		if rolesKeptForever(opts, kindOfSource(src)) {
			continue
		}
		if f := files[src.Path]; f != nil && !f.first.IsZero() && f.first.Before(cutoff) {
			return true
		}
	}
	return false
}

func (d *dbPath) tracef(what string, start time.Time, n int) {
	d.trace.printf("%s: %d ms, %d", what, time.Since(start).Milliseconds(), n)
}

// checkDBOnlyDirty applies the same loaded boundary and warning as the wait reader to every ordinary DB-only form.
func (d *dbPath) checkDBOnlyDirty(sources []source) error {
	for _, src := range sources {
		f := d.files[src.Path]
		if f == nil || f.dirty == 0 {
			d.noteCut(f, src.ID)
			continue
		}
		if err := d.checkDBOnlyFile(f, src.ID); err != nil {
			return err
		}
	}
	return nil
}

// dropUnloaded leaves out of a search in all transcripts those the database has no line of yet, new or read again from
// the start, and names them: one such transcript must not refuse the answer about the rest.
func (d *dbPath) dropUnloaded(sources []source, stderr io.Writer) []source {
	return slices.DeleteFunc(sources, func(src source) bool {
		f := d.files[src.Path]
		if f == nil || f.dirty == 0 || f.lines > 0 {
			return false
		}
		fmt.Fprintf(stderr, "%s: строк в базе пока нет, в ответ не вошёл\n", src.ID)
		d.unloaded = append(d.unloaded, src.ID)
		return true
	})
}

func (d *dbPath) checkDBOnlyFile(f *dbFile, id string) error {
	if f == nil {
		return nil
	}
	row := newTranscriptDBFile(f.id, f.path, f.kind, f.session, f.parent, f.desc, f.lines, f.evLines, uint8(f.dirty), f.ingested, f.size)
	if err := d.noteDBOnlyDirty(row, id); err != nil {
		return err
	}
	d.noteCut(f, id)
	return nil
}

// noteCut says that lines of the transcript a call is about are not whole in the database; a search in all of them is
// not about one.
func (d *dbPath) noteCut(f *dbFile, id string) {
	if f != nil && f.cutLines > 0 && !d.opts.all {
		d.noteOnce(f.path+" cut", "%s: урезанных строк %d: они длиннее 256 МиБ, картинок и вложений (а то и всего текста) в базе нет\n", id, f.cutLines)
	}
}

// noteOnce prints a notice on stderr the first time key comes.
func (d *dbPath) noteOnce(key, format string, args ...any) {
	d.waitDirtyMu.Lock()
	defer d.waitDirtyMu.Unlock()
	if d.waitDirtySeen == nil {
		d.waitDirtySeen = make(map[string]bool)
	}
	if !d.waitDirtySeen[key] {
		d.waitDirtySeen[key] = true
		if d.waitStderr != nil {
			fmt.Fprintf(d.waitStderr, format, args...)
		}
	}
}

// fileSnapshot is the files FINAL row whose id a query reads. All database-only row limits come from this snapshot,
// including clean files; never substitute an unlimited boundary for a clean row.
func (d *dbPath) fileSnapshot(id uint64) *dbFile {
	return d.filesByID[id]
}

func (d *dbPath) snapshotLineParams(ids []uint64, events bool) []uint64 {
	lines := make([]uint64, len(ids))
	for i, id := range ids {
		if f := d.fileSnapshot(id); f != nil {
			if events {
				lines[i] = uint64(f.evLines)
			} else {
				lines[i] = uint64(f.lines)
			}
		}
	}
	return lines
}

func newTranscriptDBFile(id uint64, path, kind, session, parent, description string, lines, evLines int, dirty uint8, ingested, size uint64) transcriptdb.File {
	return transcriptdb.File{ID: id, Path: path, Kind: kind, Session: session, Parent: parent, Description: description,
		Lines: uint32(lines), EvLines: uint32(evLines), Dirty: dirty, Ingested: ingested, Size: size}
}

// noteDBOnlyDirty is shared by wait and ordinary database forms. Lines is the trusted boundary of an in-progress load.
func (d *dbPath) noteDBOnlyDirty(row transcriptdb.File, id string) error {
	if err := d.validateDBOnlySelectedSnapshot(row); err != nil {
		return err
	}
	return d.warnDBOnlyDirty(row, id)
}

// validateDBOnlySelectedSnapshot checks each dirty files FINAL row once after it has been selected to answer.
func (d *dbPath) validateDBOnlySelectedSnapshot(row transcriptdb.File) error {
	if row.Dirty == 0 {
		return nil
	}
	d.waitDirtyMu.Lock()
	if d.dirtyValidated == nil {
		d.dirtyValidated = make(map[uint64]dirtyValidationResult)
	}
	if result, ok := d.dirtyValidated[row.ID]; ok {
		d.waitDirtyMu.Unlock()
		return result.err
	}
	err := d.validateDBOnlyDirty(row)
	d.dirtyValidated[row.ID] = dirtyValidationResult{err: err}
	d.waitDirtyMu.Unlock()
	return err
}

// warnDBOnlyDirty prints the deferred notice for a snapshot that has already been validated.
func (d *dbPath) warnDBOnlyDirty(row transcriptdb.File, id string) error {
	if row.Dirty == 0 {
		return nil
	}
	d.noteOnce(row.Path, "%s: догружается, учтено строк %d\n", id, row.Lines)
	return nil
}

func (d *dbPath) validateDBOnlyDirty(row transcriptdb.File) error {
	if validateDBOnlyDirtyHook != nil {
		validateDBOnlyDirtyHook()
	}
	if row.DirtyWithoutLines() {
		return fmt.Errorf("transcript is loaded in part (dirty=%d, ingested=%d, size=%d, lines=%d, ev_lines=%d)",
			row.Dirty, row.Ingested, row.Size, row.Lines, row.EvLines)
	}
	return nil
}

func (d *dbPath) query(q chQuery) ([][]string, error) { return d.queryIn(d.ctx, q) }

func (d *dbPath) queryIn(ctx context.Context, q chQuery) ([][]string, error) {
	start := time.Now()
	rows, err := d.c.SelectTSV(ctx, q)
	d.trace.printf("%s %d ms, %d rows, err %v", q.Name, time.Since(start).Milliseconds(), len(rows), err)
	return rows, err
}

// candidateWindow and candidateSQL bound the lookup by candidates: on longer periods it reads most of the table twice
// and costs more CPU than FINAL alone, and a condition written twice must stay far below max_query_size (256 KiB).
const (
	candidateWindow = 14 * 24 * time.Hour
	candidateSQL    = 64 << 10
)

// filesFrom is the FROM and WHERE of the files under w. FINAL over the whole table reads every column of every
// version, so a narrow condition finds its candidates first. Any version that matches makes the file a candidate: the
// newest version that matches is always among them, and the outer condition drops the rest.
func filesFrom(w where) string {
	if w.wide || len(w.sql) > candidateSQL {
		return " FROM files FINAL WHERE " + w.sql
	}
	return " FROM files FINAL WHERE file_id IN (SELECT file_id FROM files WHERE " + w.sql + ") AND (" + w.sql + ")"
}

func (d *dbPath) loadFiles() error {
	ctx := withDBTimeout(d.ctx, filesTimeout)
	where, err := d.filePredicate()
	if err != nil {
		return err
	}
	from := filesFrom(where)
	ask := func(starts, ofLines string) ([][]string, error) {
		return d.queryIn(ctx, chQuery{Name: "files", SQL: "SELECT file_id, path, name, description, lines, ev_lines, " +
			"intDiv(ver, 1000000), bad, toUnixTimestamp64Milli(toDateTime64(mtime, 3, 'UTC')), " +
			"toUnixTimestamp64Milli(first_ts), session, parent, kind, project, cwd, dirty, ingested, size, " + starts +
			", agent_type, parent_agent_id, tool_use_id, is_fork, " + ofLines + from,
			Params: where.params})
	}
	rows, err := ask("toUnixTimestamp64Milli(start_ts), start_lines", "el_from, cut_lines")
	// a table the loader has not migrated yet: every row is one loaded before the start columns, event_lines
	// and cut_lines
	if server := (*chServerError)(nil); errors.As(err, &server) && server.UnknownColumn() {
		rows, err = ask("0, 0", "1, 0")
	}
	if err != nil {
		return err
	}
	d.files = make(map[string]*dbFile, len(rows))
	d.filesByID = make(map[uint64]*dbFile, len(rows))
	for _, row := range rows {
		if len(row) != 26 {
			return fmt.Errorf("files: %d fields in a row, want 26", len(row))
		}
		p := fields{row: row}
		f := &dbFile{id: p.uint(0), path: row[1], name: row[2], desc: row[3], lines: p.int(4), evLines: p.int(5),
			loaded: time.UnixMilli(int64(p.uint(6))), bad: p.int(7), mtime: time.UnixMilli(int64(p.uint(8))),
			session: row[10], parent: row[11], kind: row[12], project: row[13], cwd: row[14], dirty: p.int(15),
			agent:    transcript.AgentMeta{Type: row[20], ParentAgent: row[21], ToolUseID: row[22], Fork: row[23] == "true"},
			ingested: p.uint(filesIngestedField), size: p.uint(filesSizeField), startLines: p.int(filesStartLinesField), elFrom: p.int(filesElFromField),
			cutLines: p.int(filesCutLinesField)}
		if first := p.uint(9); first != 0 {
			f.first = time.UnixMilli(int64(first))
		}
		if start := p.uint(18); start != 0 {
			f.storedStart = time.UnixMilli(int64(start))
		}
		if p.err != nil {
			return fmt.Errorf("files: %w", p.err)
		}
		// A path written again after its file was deleted gets a new id: the later row is the file there now.
		if old := d.files[f.path]; old != nil && old.loaded.After(f.loaded) {
			continue
		}
		if old := d.files[f.path]; old != nil && old.id != f.id {
			delete(d.filesByID, old.id)
		}
		d.files[f.path] = f
		d.filesByID[f.id] = f
	}
	// --until leaves out of --all the transcripts that start after it; a session call names its transcripts.
	if d.opts.all && !d.opts.until.IsZero() {
		if err := d.loadFileStarts(); err != nil {
			return err
		}
	}
	return nil
}

func (d *dbPath) loadFileStarts() error {
	files := make([]*dbFile, 0, len(d.files))
	byID := make(map[uint64]*dbFile, len(d.files))
	for _, f := range d.files {
		base := filepath.Base(f.path)
		if stamp, ok := strings.CutPrefix(base, "rollout-"); ok && len(stamp) >= len("2006-01-02T15-04-05") {
			if at, err := time.ParseInLocation("2006-01-02T15-04-05", stamp[:len("2006-01-02T15-04-05")], time.Local); err == nil {
				f.start = at
				continue
			}
		}
		// the loader's start: its first timestamp, or none in all the first lines of the row
		if !f.storedStart.IsZero() || f.startLines >= min(f.lines, transcript.SourceStartLines) {
			f.start = f.storedStart
			continue
		}
		// A row loaded before the loader stored starts. Its lines were written by its mtime, which older rows
		// keep in whole seconds: a transcript modified a second before --until or earlier starts by then.
		if !f.mtime.Add(time.Second).After(d.opts.until) {
			continue
		}
		// Match transcript.sourceStart: use the first parseable timestamp in
		// the first 64 raw lines, including service rows and out-of-order events.
		files = append(files, f)
		byID[f.id] = f
	}
	for start := 0; start < len(files); start += dbFileStartBatchSize {
		end := min(start+dbFileStartBatchSize, len(files))
		ids := make([]uint64, 0, end-start)
		for _, f := range files[start:end] {
			ids = append(ids, f.id)
		}
		if err := d.loadFileStartRows(ids, byID, "line = 1", "files-start-first"); err != nil {
			return err
		}
		unresolved := make([]uint64, 0, len(ids))
		for _, id := range ids {
			if f := byID[id]; f != nil && f.start.IsZero() {
				unresolved = append(unresolved, id)
			}
		}
		if len(unresolved) > 0 {
			if err := d.loadFileStartRows(unresolved, byID, "line BETWEEN 2 AND 64", "files-start-rest"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *dbPath) loadFileStartRows(ids []uint64, byID map[uint64]*dbFile, linePredicate, name string) error {
	params := map[string]string{"files": chUints(ids)}
	sql := "SELECT file_id, line, JSONExtractString(raw, 'timestamp') FROM raw WHERE file_id IN {files:Array(UInt64)} AND " + linePredicate
	lines := d.snapshotLineParams(ids, false)
	params["file_lines"] = chUints(lines)
	sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0))"
	rows, err := d.query(chQuery{Name: name, SQL: sql + " ORDER BY file_id, line", Params: params})
	if err != nil {
		return err
	}
	seen := map[uint64]bool{}
	for _, row := range rows {
		if len(row) != 3 {
			return fmt.Errorf("files start: got %d fields, want 3", len(row))
		}
		id, err := strconv.ParseUint(row[0], 10, 64)
		if err != nil {
			return fmt.Errorf("files start: parse file id %q: %w", row[0], err)
		}
		f := byID[id]
		if f == nil || seen[id] {
			continue
		}
		if at, e := time.Parse(time.RFC3339Nano, row[2]); e == nil {
			f.start = at
			seen[id] = true
		}
	}
	return nil
}

func (d *dbPath) filePredicate() (where, error) {
	if d.opts.all {
		return d.allFilePredicate(), nil
	}
	return d.sessionFilePredicate()
}

func (d *dbPath) allFilePredicate() where {
	w := where{params: map[string]string{}}
	since := d.opts.since
	if since.IsZero() {
		since = d.e.now.Add(-sinceDefault)
	}
	w.params["file_since"] = chTime(since)
	w.wide = d.e.now.Sub(since) > candidateWindow
	conds := []string{"mtime >= {file_since:DateTime64(3, 'UTC')}"}
	if !d.opts.codex {
		conds = append(conds, "kind != 'codex'")
	}
	if !d.opts.codexExt {
		conds = append(conds, "kind != '"+transcriptdb.KindCodexExt+"'")
	}
	if d.opts.noSubagents {
		conds = append(conds, "kind != 'sub'")
	}
	if d.opts.project != "" {
		w.params["project"], w.params["folder"] = d.opts.project, projectFolder(d.opts.project)
		conds = append(conds, "((kind IN "+codexKindsSQL+" AND (position(path, {project:String}) > 0 OR position(cwd, {project:String}) > 0)) OR (kind NOT IN "+codexKindsSQL+" AND (position(path, {project:String}) > 0 OR position(path, {folder:String}) > 0 OR position(project, {folder:String}) > 0)) )")
	}
	w.sql = strings.Join(conds, " AND ")
	return w
}

func (d *dbPath) sessionFilePredicate() (where, error) {
	args := append([]string(nil), d.opts.args...)
	refs, err := splitRefs(args)
	if err != nil {
		return where{}, err
	}
	if len(refs) > 0 {
		args = make([]string, 0, len(refs))
		seen := make(map[string]bool, len(refs))
		for _, ref := range refs {
			if !seen[ref.id] {
				args = append(args, ref.id)
				seen[ref.id] = true
			}
		}
	}
	if len(args) == 0 && d.e.sessionID != "" {
		args = []string{d.e.sessionID}
	}
	if len(args) == 0 {
		return where{sql: "0"}, nil
	}
	alive, aliveErr := session.ForHome(d.e.home).Alive()
	if aliveErr != nil && len(alive) == 0 {
		return where{}, fmt.Errorf("read live session names: %w", aliveErr)
	}
	if aliveErr != nil {
		d.trace.printf("live session registry: %v", aliveErr)
	}
	var find string
	var params map[string]string
	if len(refs) > 0 {
		find, params = transcript.RefEventFilesWhere(d.e.home, args, alive)
	} else {
		find, params = transcript.RefFilesWhere(d.e.home, args, alive)
	}
	if find == "" {
		return where{sql: "0"}, nil
	}
	if d.opts.subagents {
		find += " OR parent IN (SELECT session FROM files FINAL WHERE " + find + ")"
	}
	return where{sql: "(" + find + ")", params: params}, nil
}

// fields reads typed fields of one answer row; the first that does not parse is kept in err.
type fields struct {
	row []string
	err error
}

func (p *fields) uint(i int) uint64 {
	n, err := strconv.ParseUint(p.row[i], 10, 64)
	if err != nil && p.err == nil {
		p.err = fmt.Errorf("field %d %q: %w", i+1, p.row[i], err)
	}
	return n
}

func (p *fields) int(i int) int { return int(p.uint(i)) }

// resolve selects only names and metadata in files FINAL; an unlisted disk path is invisible here.
func (d *dbPath) resolve() ([]source, error) {
	if d.opts.all {
		return d.resolveAll()
	}
	return d.resolveSessions()
}

func (d *dbPath) resolveSessions() ([]source, error) {
	args := d.opts.args
	if len(args) == 0 {
		if d.e.sessionID == "" {
			return nil, errors.New("no SESSION and not inside a Claude Code session; name one or use --all")
		}
		args = []string{d.e.sessionID}
	}
	var out []source
	var namedSources []source
	for _, arg := range args {
		path, err := d.find(arg)
		if err != nil {
			return namedSources, err
		}
		f := d.files[path]
		if f == nil {
			return namedSources, fmt.Errorf("resolved path %s is missing from files", path)
		}
		src := d.source(f)
		out = append(out, src)
		namedSources = append(namedSources, src)
		if d.opts.subagents {
			subs, err := d.subagentSources(path, src)
			if err != nil {
				return namedSources, err
			}
			// A rotated parent can still be queried with its stored children.
			// Never enumerate a subagent directory to discover new sessions.
			if len(subs) == 0 {
				if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
					subs = d.dbSubSources(path)
				}
			}
			out = append(out, subs...)
		}
	}
	d.namedSources = namedSources
	return out, nil
}

// dbSubSources returns the stored children of a rotated parent.
func (d *dbPath) dbSubSources(parentPath string) []source {
	parent := d.files[parentPath]
	if parent == nil {
		return nil
	}
	parentID := parent.session
	if parentID == "" {
		parentID = sourceFullID(source{Path: parentPath, ID: parentPath})
	}
	var out []source
	for _, f := range d.files {
		if f.kind == "sub" && f.parent == parentID {
			out = append(out, d.source(f))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func (d *dbPath) subagentSources(path string, parent source) ([]source, error) {
	prefix := strings.TrimSuffix(path, ".jsonl") + "/subagents/agent-"
	var files []*dbFile
	for _, f := range d.files {
		if f.kind == "sub" && f.parent == parent.ID && strings.HasPrefix(f.path, prefix) {
			files = append(files, f)
		}
	}
	slices.SortFunc(files, func(a, b *dbFile) int { return strings.Compare(a.path, b.path) })
	var out []source
	for _, f := range files {
		// files FINAL retains removed paths; match SubSources by checking each candidate on disk.
		if _, err := os.Stat(f.path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("stat subagent %s: %w", f.path, err)
		}
		out = append(out, d.source(f))
	}
	return out, nil
}

func (d *dbPath) resolveAll() ([]source, error) {
	since := d.opts.since
	if since.IsZero() {
		since = d.e.now.Add(-sinceDefault)
	}
	var out []source
	for _, f := range d.files {
		if !d.selectedAll(f, since) {
			continue
		}
		out = append(out, d.source(f))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// source builds the transcript identity and subagent metadata held in files FINAL.
func (d *dbPath) source(f *dbFile) source {
	src := transcript.NewSource(f.path)
	src.ParentID, src.Description = f.parent, f.desc
	if f.kind == "sub" {
		if f.session != "" {
			src.ID = f.session
		} else {
			src.ID = transcript.SubAgentID(f.path)
			src.ID = src.ID[:min(8, len(src.ID))]
		}
		src.Agent = f.agent
	}
	return src
}

func (d *dbPath) selectedAll(f *dbFile, since time.Time) bool {
	if f.mtime.Before(since) || !d.opts.until.IsZero() && f.start.After(d.opts.until) {
		return false
	}
	if f.kind == "codex" && !d.opts.codex || f.kind == transcriptdb.KindCodexExt && !d.opts.codexExt || f.kind == "sub" && d.opts.noSubagents {
		return false
	}
	if d.opts.project == "" {
		return true
	}
	if transcriptdb.IsCodexKind(f.kind) {
		return strings.Contains(f.path, d.opts.project) || strings.Contains(f.cwd, d.opts.project)
	}
	folder := projectFolder(d.opts.project)
	return strings.Contains(f.path, d.opts.project) || strings.Contains(f.path, folder) || strings.Contains(f.project, folder)
}

// projectFolder is the text of --project as the name of a project folder has it: that of a path given in full.
func projectFolder(project string) string {
	if !strings.HasPrefix(project, "/") {
		return project
	}
	return session.ProjectFolder(project)
}

func (d *dbPath) find(arg string) (string, error) {
	src, _, _, err := d.findEvents(transcript.RefName(arg, d.e.home))
	if err != nil {
		return "", err
	}
	return src.Path, nil
}

// linkNamesSQL reads the paths of the files whose session is one of ids, or is no id of linkLength characters. It
// takes the newest version of each by argMax: FINAL would merge the parts whole to read the same few files.
const linkNamesSQL = "SELECT argMax(path, ver) FROM files WHERE file_id IN (SELECT file_id FROM files WHERE " +
	"session IN {ids:Array(String)} OR length(session) != {length:Int32}) " +
	"GROUP BY file_id HAVING argMax(kind, ver) != '" + transcriptdb.KindCodexExt + "'"

// linkNames are the paths whose ids may start as the links of sources do. They include files outside this call's
// project and time window: short links must be unique across all indexed sessions. The session column holds the first
// linkLength characters of an id: a session that starts otherwise cannot make a link longer. External Codex links are
// paths and need no names.
func (d *dbPath) linkNames(sources []source) ([]string, error) {
	starts := map[string]bool{}
	params := map[string]string{"length": strconv.Itoa(linkLength)}
	for _, src := range sources {
		if f := d.files[src.Path]; f != nil && f.kind == transcriptdb.KindCodexExt {
			continue
		}
		id := sourceFullID(src)
		if len(id) < linkLength {
			params["length"] = "-1" // any longer id may start with this one: every session is asked for
		}
		starts[id[:min(linkLength, len(id))]] = true
	}
	if len(starts) == 0 {
		return nil, nil
	}
	params["ids"] = chStrings(slices.Sorted(maps.Keys(starts)))
	rows, err := d.query(chQuery{Name: "link_names", SQL: linkNamesSQL, Params: params, Settings: url.Values{"max_threads": {"1"}}})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		if len(row) != 1 {
			return nil, fmt.Errorf("link names: %d fields in a row, want 1", len(row))
		}
		names = append(names, row[0])
	}
	return names, nil
}

// codexKindsSQL — the kinds of Codex rollouts as an SQL list: their project filter reads cwd.
const codexKindsSQL = "('codex', '" + transcriptdb.KindCodexExt + "')"

// kindOfSource is the kind column of the events of a source the database does not name: a rollout under a Codex
// root outside worker is codex-ext there, its files row tells (storedHits).
func kindOfSource(src source) string {
	switch {
	case waitrec.IsRollout(src.Path):
		return "codex"
	case src.ParentID != "":
		return "sub"
	}
	return "claude"
}

// where is the condition of the events of the call in the files ids, with its parameters, settings and the table it
// reads.
type where struct {
	sql      string
	params   map[string]string
	settings url.Values
	table    *transcriptdb.Table
	wide     bool // a period that covers a large part of the files
}

func (d *dbPath) where(ids []uint64, kinds []string) (where, error) {
	return d.whereOptions(d.opts, ids, kinds)
}

func (d *dbPath) whereOptions(opts options, ids []uint64, kinds []string) (where, error) {
	w := where{params: map[string]string{}, settings: url.Values{}}
	if opts.raw != "" || opts.grep != "" {
		// the texts a search reads are long: small blocks keep the memory all queries of the server share
		maps.Copy(w.settings, rawSettings)
	}
	roles := make([]string, 0, len(opts.roles))
	for _, r := range transcript.Roles {
		if opts.roles[r] {
			roles = append(roles, string(r))
		}
	}
	w.params["files"] = chUints(ids)
	w.params["kinds"] = chStrings(kinds)
	w.params["roles"] = chStrings(roles)
	conds := []string{"file_id IN {files:Array(UInt64)}", "kind IN {kinds:Array(String)}", "role IN {roles:Array(String)}"}
	// a row past ev_lines of the files row is not confirmed: a load still running or stopped before its files row
	// writes it; the listing ends where the files row says, and nothing is read from disk
	evLines := d.snapshotLineParams(ids, true)
	w.params["ev_lines"] = chUints(evLines)
	conds = append(conds, "line <= transform(file_id, {files:Array(UInt64)}, {ev_lines:Array(UInt64)}, toUInt64(0))")
	filter, err := eventFilter(opts, w.params, manyEvents(opts, evLines))
	if err != nil {
		return w, err
	}
	conds = append(conds, filter...)
	if opts.raw != "" {
		conds = append(conds, rawLinesSQL)
		w.table = d.rawLines
	}
	w.sql = strings.Join(conds, " AND ")
	return w, nil
}

// contextRows reads the events that match --grep and those within -C of one in its file, in the roles and the time of
// the call. The server finds the neighbours: over months the files with a match have millions of events, and all of
// them do not fit in this process. The texts of the shown events are read after the sort.
func (d *dbPath) contextRows(ids []uint64, kinds []string) ([][]string, error) {
	matched, err := d.where(ids, kinds)
	if err != nil {
		return nil, err
	}
	opts := d.opts
	opts.grep = ""
	all, err := d.whereOptions(opts, ids, kinds)
	if err != nil {
		return nil, err
	}
	count, order := d.lastEvents(matched)
	radius := min(d.opts.context, maxContext)
	return d.query(chQuery{Name: "events-context", SQL: "SELECT file_id, line, seq, toUnixTimestamp64Milli(ts), role, who, subtype, '', 0, '', 0" + count +
		" FROM (SELECT file_id, line, seq, ts, role, who, subtype, max((file_id, line, seq, role) IN " +
		"(SELECT file_id, line, seq, role FROM events WHERE " + matched.sql + ")) OVER (PARTITION BY file_id ORDER BY line, seq ROWS BETWEEN " +
		strconv.Itoa(radius) + " PRECEDING AND " + strconv.Itoa(radius) + " FOLLOWING) AS near FROM events WHERE " + all.sql + ") WHERE near" + order,
		Params: matched.params, Settings: matched.settings, Table: matched.table})
}

// maxContext bounds -C in a query: the server takes no larger number there, and no transcript has as many events.
const maxContext = 1 << 30

// rawLinesSQL keeps the events of the lines of rawLines, the table raw_lines: a row of a file and its lines.
const (
	rawLinesSQL     = "(file_id, line) IN (SELECT file_id, arrayJoin(lines) FROM raw_lines)"
	rawLinesTable   = "raw_lines"
	rawLinesColumns = "file_id UInt64, lines Array(UInt32)"
)

// readRawLines finds the lines of the files --raw matches and returns them as a table to send with the queries over the
// events: sending the numbers, a few bytes a line even when a common word matches most of them, costs far less than a
// second search. No match is a table without rows. event_lines has an index and is searched first; raw is read for the
// files event_lines lacks lines of. The time of a query is limited, so these go in passes of at most rawPassBytes: a
// search over months takes more passes, not a longer one.
func (d *dbPath) readRawLines(inDB []stored) (*transcriptdb.Table, error) {
	var tsv strings.Builder
	add := func(rows [][]string) error {
		for _, row := range rows {
			if len(row) != 2 {
				return fmt.Errorf("raw-lines: %d fields in a row, want 2", len(row))
			}
			tsv.WriteString(row[0] + "\t" + row[1] + "\n")
		}
		return nil
	}
	long := len(rawPasses(inDB)) > 1
	var lined []*dbFile
	var unlined []stored
	for _, s := range inDB {
		if d.inEventLines(s.file) {
			lined = append(lined, s.file)
		} else {
			unlined = append(unlined, s)
		}
	}
	if len(lined) > 0 {
		rows, err := d.readEventLines(lined, long)
		if err != nil {
			return nil, err
		}
		if err := add(rows); err != nil {
			return nil, err
		}
	}
	cond, params, err := rawCondition(d.opts.raw)
	if err != nil {
		return nil, err
	}
	sql := "SELECT file_id, groupArray(line) FROM raw WHERE file_id IN {files:Array(UInt64)} AND " + cond +
		" AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0))" +
		" GROUP BY file_id"
	ctx := d.ctx
	if long {
		ctx = withLongRead(ctx)
	}
	for _, ids := range rawPasses(unlined) {
		params["files"] = chUints(ids)
		params["file_lines"] = chUints(d.snapshotLineParams(ids, false))
		rows, err := d.queryIn(ctx, chQuery{Name: "raw-lines", SQL: sql, Params: params, Settings: rawSettings})
		if err != nil {
			return nil, err
		}
		if err := add(rows); err != nil {
			return nil, err
		}
	}
	return &transcriptdb.Table{Name: rawLinesTable, Columns: rawLinesColumns, TSV: tsv.String()}, nil
}

// rawPassBytes is what one query over raw reads: a quiet machine searches 1–2 GiB a second, and the server has 30
// seconds to start the answer.
const rawPassBytes = 8 << 30

// rawPasses splits the files into passes of at most rawPassBytes, a larger file alone. The files go in the order of
// raw, by ID, so neighbour passes do not read the same blocks.
func rawPasses(inDB []stored) [][]uint64 {
	files := make([]*dbFile, len(inDB))
	for i, s := range inDB {
		files[i] = s.file
	}
	slices.SortFunc(files, func(a, b *dbFile) int { return cmp.Compare(a.id, b.id) })
	var passes [][]uint64
	var size uint64
	for _, f := range files {
		if len(passes) == 0 || size+f.size > rawPassBytes {
			passes, size = append(passes, nil), 0
		}
		last := len(passes) - 1
		passes[last] = append(passes[last], f.id)
		size += f.size
	}
	return passes
}

// manyEvents tells that the files with these lines may have so many events in the window that their hay takes longer to
// read than the dictionary of its index.
func manyEvents(opts options, evLines []uint64) bool {
	var lines uint64
	for _, n := range evLines {
		lines += n
	}
	until := opts.until
	if until.IsZero() {
		until = time.Now()
	}
	return lines > manyLines && until.Sub(opts.since) > 5*24*time.Hour
}

// eventFilter is the conditions of --since, --until and --grep over the events table; their parameters go to params.
// many is what manyEvents tells of the files.
func eventFilter(opts options, params map[string]string, many bool) ([]string, error) {
	var conds []string
	if !opts.since.IsZero() {
		// ts holds milliseconds: an event at the same millisecond as since but before it in finer time is out
		since := opts.since.Truncate(time.Millisecond)
		if since.Before(opts.since) {
			since = since.Add(time.Millisecond)
		}
		params["since"] = chTime(since)
		conds = append(conds, "ts >= {since:DateTime64(3, 'UTC')}")
	}
	if !opts.until.IsZero() {
		params["until"] = chTime(opts.until)
		conds = append(conds, "ts <= {until:DateTime64(3, 'UTC')}")
	}
	if opts.grep != "" {
		cond, grepParams, err := grepCondition(opts.grep, many)
		if err != nil {
			return nil, err
		}
		conds = append(conds, cond)
		maps.Copy(params, grepParams)
	}
	return conds, nil
}

// stored is a source and what the database has of it.
type stored struct {
	src  source
	file *dbFile
}

// result combines the matching events with link IDs and diagnostics.
func (d *dbPath) result(sources []source) (result, error) {
	res := result{names: map[string]string{}, files: len(sources), unloaded: d.unloaded}
	for path, f := range d.files {
		if f.name != "" {
			res.names[path] = f.name
		}
	}
	var inDB []stored
	for _, src := range sources {
		f := d.files[src.Path]
		if f == nil {
			return result{}, fmt.Errorf("transcript %s is not in the database", src.Path)
		}
		inDB = append(inDB, stored{src: src, file: f})
	}
	var all []sortedHit
	if d.listsAll() {
		d.list = &storedList{}
		res.list = d.list
	}
	if len(inDB) > 0 {
		var err error
		if all, res.raw, err = d.hitsAndRaw(inDB); err != nil {
			return result{}, err
		}
	}
	bad := map[string]badLines{}
	if err := d.badLines(inDB, bad); err != nil {
		return result{}, err
	}
	firstBad := ""
	for _, src := range sources {
		b := bad[src.Path]
		res.bad += b.n
		if b.first != nil && firstBad == "" {
			firstBad = src.Path
		}
	}
	if err := d.order(all); err != nil {
		return result{}, err
	}
	res.hits, res.unlisted, res.countedFrom = make([]hit, len(all)), d.unlisted, d.countedFrom
	for i := range all {
		res.hits[i] = all[i].hit
	}
	if err := d.linkIDs(&res, sources, firstBad); err != nil {
		return result{}, err
	}
	if firstBad != "" {
		res.firstBad = fmt.Errorf("%s %w", res.linkIDs[firstBad], bad[firstBad].first)
	}
	return res, nil
}

// order sorts the events and reads the texts of those shown when their query gave none.
func (d *dbPath) order(all []sortedHit) error {
	start := time.Now()
	if d.list != nil {
		d.list.sort()
		d.tracef("sort", start, d.list.total)
		return nil
	}
	sortHits(all)
	d.tracef("sort", start, len(all))
	switch {
	case d.opts.around > 0:
		return d.aroundTexts(all)
	case (d.listsLast() || d.opts.context > 0) && !d.opts.json:
		return d.listedTexts(all)
	}
	return nil
}

// linkIDs gives res the link ids of the transcripts its answer names.
func (d *dbPath) linkIDs(res *result, sources []source, firstBad string) error {
	start := time.Now()
	linked := linkedSources(res.shownHits(d.opts), firstBad, d.opts)
	names, err := d.linkNames(linked)
	if err != nil {
		return err
	}
	var liveNames map[string]bool
	liveNames, res.liveErr = liveSessionNames(d.e.home)
	res.linkIDs = sourceLinkIDs(linked, sources, names, d.e.home, liveNames)
	d.tracef("link ids", start, len(res.linkIDs))
	return nil
}

const (
	recentWindow = 3 * 24 * time.Hour
	countedWhole = 8 * 24 * time.Hour // a window up to this, the week of the default with it, is counted to the end
)

// Variables for the tests.
var (
	commonFound        = 3_000     // events or lines of a text found in recentWindow: older ones are left out of the count
	manyLines   uint64 = 1_000_000 // of files, for manyEvents
)

// hitsAndRaw are the events of the sources and what --raw matched beyond them. The last events of a common word are in
// the last days, and a search of weeks for it only counts the rest for ten seconds and more. So the last three days are
// read first, and the rest when they do not fill the listing or the word is not common. A regular expression is matched
// against every text the indexes leave, so its older events are not counted whenever the listing is full. With -C all of it is read: an old
// match has neighbours in the last days when its session went on.
func (d *dbPath) hitsAndRaw(inDB []stored) ([]sortedHit, rawSummary, error) {
	lines := make([]uint64, len(inDB))
	for i, s := range inDB {
		lines[i] = uint64(s.file.evLines)
	}
	until := d.opts.until
	if until.IsZero() {
		until = d.e.now
	}
	since, recent := d.opts.since, until.Add(-recentWindow)
	from := since
	if from.IsZero() && d.opts.all {
		from = d.e.now.Add(-sinceDefault)
	}
	d.many = manyEvents(d.opts, lines)
	if d.opts.raw == "" && d.opts.grep == "" || !d.listsLast() || d.opts.around > 0 || d.opts.context > 0 || !d.many || !from.Before(until.Add(-countedWhole)) {
		return d.windowHits(inDB)
	}
	d.opts.since = recent
	hits, raw, err := d.windowHits(slices.DeleteFunc(slices.Clone(inDB), func(s stored) bool { return s.file.mtime.Before(recent) }))
	d.opts.since = since
	if err != nil {
		return nil, rawSummary{}, err
	}
	found := len(hits) + d.unlisted
	if d.rawLines != nil {
		found = max(found, strings.Count(d.rawLines.TSV, ",")) // lines of one file go with a comma between
	}
	common := commonFound
	if pattern := cmp.Or(d.opts.raw, d.opts.grep); regexp.QuoteMeta(pattern) != pattern {
		common = 0
	}
	if len(hits) >= d.opts.max && found >= common {
		d.countedFrom, raw.since = recent, recent
		return hits, raw, nil
	}
	d.rawLines, d.unlisted = nil, 0
	return d.windowHits(inDB)
}

// windowHits are hitsAndRaw of the window of the call; the events and the summary take the lines of one pass over raw.
func (d *dbPath) windowHits(inDB []stored) ([]sortedHit, rawSummary, error) {
	if d.opts.raw != "" {
		lines, err := d.readRawLines(inDB)
		if err != nil {
			return nil, rawSummary{}, err
		}
		if lines.TSV == "" {
			return nil, rawSummary{}, nil // no line matched: no events, shown or hidden
		}
		d.rawLines = lines
	}
	rawDone, cancelRaw := d.startRawSummary(inDB)
	defer cancelRaw()
	hits, err := d.storedHits(inDB)
	if err != nil || rawDone == nil {
		return hits, rawSummary{}, err
	}
	return hits, <-rawDone, nil
}

// startRawSummary counts on the server, beside the event query, what --raw matched but the listing leaves out
// (rawSummary). The channel is nil when there is nothing to count: no --raw, no role hidden, or --usage, whose report
// has no such note. The cancel func stops the count once the call no longer waits for it.
func (d *dbPath) startRawSummary(inDB []stored) (<-chan rawSummary, context.CancelFunc) {
	hidden := slices.ContainsFunc(transcript.Roles, func(role transcript.Role) bool { return !d.opts.roles[role] })
	if d.opts.raw == "" || d.opts.usage || !hidden {
		return nil, func() {}
	}
	// a slow count drops only the note, so it gives up well before the call does: at half of the time left
	left := dbQueryTimeout
	if deadline, ok := d.ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	ctx, cancel := context.WithCancel(withDBTimeout(d.ctx, left/2))
	done, ended := make(chan rawSummary, 1), make(chan struct{})
	go func() {
		defer close(ended)
		done <- d.rawSummary(ctx, inDB)
	}()
	return done, func() { // the query still holds its slot while it is being cancelled
		cancel()
		<-ended
	}
}

func (d *dbPath) rawSummary(ctx context.Context, inDB []stored) rawSummary {
	q, err := d.rawSummaryQuery(inDB)
	if err != nil {
		return rawSummary{err: err}
	}
	rows, err := d.queryIn(ctx, q)
	if err != nil {
		return rawSummary{err: err}
	}
	return parseRawSummary(rows, d.opts.roles)
}

// rawSummaryQuery is rawSummarySQL over the files of inDB with the filters of the call.
func (d *dbPath) rawSummaryQuery(inDB []stored) (chQuery, error) {
	ids := make([]uint64, len(inDB))
	kindSet := map[string]bool{}
	for i, s := range inDB {
		ids[i] = s.file.id
		kindSet[storedKind(s)] = true
	}
	evLines := d.snapshotLineParams(ids, true)
	names := make([]string, len(transcript.Roles))
	for i, role := range transcript.Roles {
		names[i] = string(role)
	}
	params := map[string]string{"files": chUints(ids), "ev_lines": chUints(evLines),
		"kinds": chStrings(slices.Sorted(maps.Keys(kindSet))), "role_names": chStrings(names),
		"visible": strconv.FormatUint(uint64(roleBits(d.opts.roles)), 10)}
	filter, err := eventFilter(d.opts, params, manyEvents(d.opts, evLines))
	if err != nil {
		return chQuery{}, err
	}
	return chQuery{Name: "raw-hidden", SQL: rawSummarySQL(filter), Params: params, Settings: rawSettings, Table: d.rawLines}, nil
}

// rawSummarySQL counts what --raw matched beyond the listing: the matched lines whose events that pass filter are
// all of hidden roles, and the bits of those roles (bit i is transcript.Roles[i]). A line counts only up to ev_lines
// of its file, as the event listing does. The lines are those of the event query (rawLinesSQL).
func rawSummarySQL(filter []string) string {
	conds := append([]string{"file_id IN {files:Array(UInt64)}", "kind IN {kinds:Array(String)}", rawLinesSQL,
		"line <= transform(file_id, {files:Array(UInt64)}, {ev_lines:Array(UInt64)}, toUInt64(0))"}, filter...)
	return "SELECT count(), groupBitOr(roles) FROM (" +
		"SELECT groupBitOr(bitShiftLeft(toUInt16(1), indexOf({role_names:Array(String)}, toString(role)) - 1)) AS roles " +
		"FROM events WHERE " + strings.Join(conds, " AND ") +
		" GROUP BY file_id, line HAVING roles != 0 AND bitAnd(roles, {visible:UInt16}) = 0)"
}

// roleBits is the set of roles as the bits of rawSummarySQL.
func roleBits(roles map[transcript.Role]bool) uint16 {
	var bits uint16
	for i, role := range transcript.Roles {
		if roles[role] {
			bits |= 1 << i
		}
	}
	return bits
}

// parseRawSummary reads the one row of rawSummarySQL; the roles it names are those visible does not show.
func parseRawSummary(rows [][]string, visible map[transcript.Role]bool) rawSummary {
	if len(rows) != 1 || len(rows[0]) != 2 {
		return rawSummary{err: fmt.Errorf("raw-hidden: got %d rows, want one row of 2 fields", len(rows))}
	}
	p := fields{row: rows[0]}
	out := rawSummary{hidden: p.int(0)}
	bits := p.uint(1)
	if p.err != nil {
		return rawSummary{err: fmt.Errorf("raw-hidden: %w", p.err)}
	}
	for i, role := range transcript.Roles {
		if bits&(1<<i) != 0 && !visible[role] {
			out.roles = append(out.roles, role)
		}
	}
	return out
}

// badLines are the unparsable lines of one file that pass the active raw prefilter.
type badLines struct {
	n     int
	first error
}

type storedRawLine struct {
	n int
	b []byte
}

// badLines replays the stored raw lines to count the bad ones that pass the active filter. Rollouts need a
// prescan of their complete contents before Feed, as the file reader does, to recognize message event records.
func (d *dbPath) badLines(inDB []stored, out map[string]badLines) error {
	var ids []uint64
	byID := map[uint64]stored{}
	for _, s := range inDB {
		if s.file.bad > 0 {
			ids = append(ids, s.file.id)
			byID[s.file.id] = s
		}
	}
	if len(ids) == 0 {
		return nil
	}
	params := map[string]string{"files": chUints(ids)}
	sql := "SELECT file_id, line, raw FROM raw WHERE file_id IN {files:Array(UInt64)}"
	lines := d.snapshotLineParams(ids, false)
	params["file_lines"] = chUints(lines)
	sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0))"
	rows, err := d.query(chQuery{Name: "bad", SQL: sql + " ORDER BY file_id, line", Params: params, Settings: rawSettings})
	if err != nil {
		return err
	}
	all := make(map[uint64][]storedRawLine, len(byID))
	for _, row := range rows {
		if len(row) != 3 {
			return fmt.Errorf("bad: %d fields in a row, want 3", len(row))
		}
		p := fields{row: row}
		id, line := p.uint(0), p.int(1)
		if p.err != nil {
			return fmt.Errorf("bad: %w", p.err)
		}
		s, ok := byID[id]
		if !ok || line > s.file.lines {
			continue
		}
		all[id] = append(all[id], storedRawLine{n: line, b: []byte(row[2])})
	}
	for id, s := range byID {
		b, err := d.storedBadLines(s, all[id])
		if err != nil {
			return err
		}
		out[s.src.Path] = b
	}
	return nil
}

func (d *dbPath) storedBadLines(s stored, lines []storedRawLine) (badLines, error) {
	fl := transcript.NewFollow()
	codex := waitrec.IsRollout(s.src.Path)
	if codex {
		for _, line := range lines {
			if err := fl.Prescan(append(bytes.Clone(line.b), '\n')); err != nil {
				return badLines{}, fmt.Errorf("bad: prescan stored line %d: %w", line.n, err)
			}
		}
	}
	messageUser, messageAgent := fl.MessageEvents()
	var bad badLines
	for _, line := range lines {
		before := fl.Meta()
		if err := fl.Feed(append(bytes.Clone(line.b), '\n'), func(transcript.Event) {}); err != nil {
			return badLines{}, fmt.Errorf("bad: parse stored line %d: %w", line.n, err)
		}
		if fl.Meta().Bad <= before.Bad || !d.f.keepsBad(line.b) {
			continue
		}
		bad.n++
		if bad.first == nil {
			first, err := storedBadLineError(line, codex, messageUser, messageAgent)
			if err != nil {
				return badLines{}, err
			}
			bad.first = first
		}
	}
	return bad, nil
}

func storedBadLineError(line storedRawLine, codex, messageUser, messageAgent bool) (error, error) {
	candidate := transcript.NewFollow()
	if codex {
		seed := []byte(`{"type":"session_meta"`)
		if messageUser {
			seed = append(seed, []byte(`,"type":"event_msg","payload":{"type":"user_message"}`)...)
		}
		if messageAgent {
			seed = append(seed, []byte(`,"type":"event_msg","payload":{"type":"agent_message"}`)...)
		}
		seed = append(seed, '}', '\n')
		if err := candidate.Prescan(seed); err != nil {
			return nil, err
		}
	}
	if err := candidate.Feed(append(bytes.Clone(line.b), '\n'), func(transcript.Event) {}); err != nil {
		return nil, fmt.Errorf("bad: parse stored line %d: %w", line.n, err)
	}
	cause := "unparsable line"
	if first := candidate.Meta().FirstBad; first != nil {
		_, cause, _ = strings.Cut(first.Error(), ": ")
	}
	return fmt.Errorf("line %d: %s", line.n, cause), nil
}

// sortedHit is a hit with the stored sequence and deterministic tie-breakers for events of one line.
type sortedHit struct {
	hit
	seq  uint64
	rank int
	part string
	off  uint64
	// key identifies a row of the database for a second read of it
	fileID uint64
}

// roleRank orders the roles of one line as a record writes them: thinking, text, then the tool calls.
var roleRank = map[transcript.Role]int{transcript.User: 0, transcript.Ask: 1, transcript.Peer: 2, transcript.Think: 3, transcript.Agent: 4,
	transcript.Cmd: 5, transcript.Out: 6, transcript.Attach: 7, transcript.Note: 8}

// sortHits is the order of scan: by time, then path, then line; the events of one line in the order the file has
// them. It sorts indices: a hit is large, and a stable sort in place moves every one of them many times.
func sortHits(hits []sortedHit) {
	order := make([]int, len(hits))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int {
		a, b := &hits[i], &hits[j]
		if c := a.ev.Time.Compare(b.ev.Time); c != 0 {
			return c
		}
		return cmp.Or(cmp.Compare(a.src.Path, b.src.Path), cmp.Compare(a.ev.Line, b.ev.Line), cmp.Compare(a.seq, b.seq), cmp.Compare(a.rank, b.rank),
			cmp.Compare(a.part, b.part), cmp.Compare(a.off, b.off), cmp.Compare(i, j))
	})
	sorted := make([]sortedHit, len(hits))
	for to, from := range order {
		sorted[to] = hits[from]
	}
	copy(hits, sorted)
}

// dbEvent is an event from its columns in the events table; text is Shown() there. The fields set here are the
// columns the table has: a new field of Event reaches this path with a new column, not with a change here.
func dbEvent(line int, ms int64, role, who, text string) transcript.Event {
	return transcript.Event{ //nolint:scattered-construction // only the columns of the events table exist here
		Line: line, Time: msToTime(ms), Role: transcript.Role(role), Who: who, Text: text}
}

// storedKind is the kind of a stored file, from its source when the row has none.
func storedKind(s stored) string {
	if s.file.kind != "" {
		return s.file.kind
	}
	return kindOfSource(s.src)
}

func (d *dbPath) storedHits(inDB []stored) ([]sortedHit, error) {
	ids := make([]uint64, 0, len(inDB))
	kindSet := map[string]bool{}
	byID := make(map[uint64]stored, len(inDB))
	for _, s := range inDB {
		ids = append(ids, s.file.id)
		kindSet[storedKind(s)] = true
		byID[s.file.id] = s
	}
	kinds := slices.Sorted(maps.Keys(kindSet))
	var (
		hits []sortedHit
		err  error
	)
	switch {
	case d.opts.usage:
		hits, err = d.usageHits(ids, kinds, byID)
	case d.list != nil:
		err = d.listRows(d.list, ids, kinds, byID)
	default:
		hits, err = d.eventRows(ids, kinds, byID)
	}
	if err != nil {
		return nil, err
	}
	return hits, nil
}

// textCut is how much of a long text a listing reads: the first cut of maskedShort and its first widening.
func textCut(width int) int { return 2 * (width + maskWindow) }

// wholeText is the longest text, in characters, a listing reads whole and cuts itself when its row has no
// flat_len: one loaded before the column, until it is recounted. The server counts the flattened length of such a
// text with regular expressions at tens of MB/s, slower than sending the text and counting it here; only a longer
// text comes as its start and that count.
var wholeText = 1 << 16

// eventTextSQL are the text and the flattened length of an event in a listing: a text up to the cut comes whole
// with 0, a longer one as its start and the length transcript.Short gives it. The loader stores that length in
// flat_len; a row without it (0 there) comes whole up to wholeText, a longer one gets it counted (flatLenSQL).
const eventTextSQL = "if((lengthUTF8(text) <= {cut:UInt32} OR (flat_len = 0 AND lengthUTF8(text) <= {whole:UInt32})) AS whole_text, " +
	"text, substringUTF8(text, 1, {cut:UInt32})), if(whole_text, 0, if(flat_len > 0, flat_len, " + flatLenSQL + "))"

// flatLenSQL is the length of transcript.Short(text, 0) in characters: spaces as unicode.IsSpace has them,
// trimmed, a line break as " ⏎ ", runs of spaces as one.
const flatLenSQL = `lengthUTF8(arrayStringConcat(arrayFilter(x -> x != '', splitByRegexp({ws:String}, ` +
	`replaceAll(replaceRegexpAll(text, {trim:String}, ''), '\n', ' ⏎ '))), ' '))`

const spaceClass = `[\t\n\v\f\r \x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}]`

// eventTextProjection is eventTextSQL for a listing of this width; its parameters go to params.
func eventTextProjection(width int, params map[string]string) string {
	params["cut"] = strconv.Itoa(textCut(width))
	params["whole"] = strconv.Itoa(max(wholeText, textCut(width)))
	params["ws"] = chString(spaceClass + "+")
	params["trim"] = chString("^" + spaceClass + "+|" + spaceClass + "+$")
	return eventTextSQL
}

type eventTextStart struct{ at, flat int }

// maxLast is the largest --max whose events are read this way: the second query names each of them.
const maxLast = 100_000

// listsLast tells that the event query gives the last --max events alone, without their texts, and how many there are: a
// search over months matches millions of events to show a hundred, and a listing of months (many) has as many. A listing
// of fewer events takes them with their texts in one query.
func (d *dbPath) listsLast() bool {
	matches := d.opts.raw != "" || d.opts.grep != ""
	return (matches || d.many && d.opts.around == 0 && d.opts.context == 0) && d.opts.max > 0 && d.opts.max <= maxLast && !d.opts.usage
}

// lastEvents are the column with the number of the events found and the order that keeps the last of them, both empty
// when the listing takes them all.
func (d *dbPath) lastEvents(w where) (count, order string) {
	if !d.listsLast() {
		return "", ""
	}
	w.params["last"] = strconv.Itoa(d.opts.max)
	return ", count() OVER ()", " ORDER BY ts DESC LIMIT {last:UInt32} WITH TIES"
}

func (d *dbPath) eventRows(ids []uint64, kinds []string, byID map[uint64]stored) ([]sortedHit, error) {
	width := d.opts.width
	var (
		rows [][]string
		err  error
	)
	if d.opts.context > 0 {
		rows, err = d.contextRows(ids, kinds)
	} else {
		rows, err = d.selectEvents("events", d.eventQuery(width), ids, kinds)
	}
	if err != nil {
		return nil, err
	}
	hits, starts, err := d.parseEventRows(rows, byID)
	if err != nil {
		return nil, err
	}
	if !d.opts.json {
		if err := d.cutEventTexts(hits, starts, width); err != nil {
			return nil, err
		}
	}
	return hits, nil
}

func (d *dbPath) eventQuery(width int) func(where) chQuery {
	return func(w where) chQuery {
		projection := "text, 0"
		if d.opts.json || d.opts.around > 0 || d.listsLast() { // the texts of the shown events are read after the sort
			projection = "'', 0"
		} else if width > 0 {
			projection = eventTextProjection(width, w.params)
		}
		count, order := d.lastEvents(w)
		return chQuery{SQL: "SELECT file_id, line, seq, toUnixTimestamp64Milli(ts), role, who, subtype, " + projection + ", _part, _part_offset" + count + " FROM events WHERE " + w.sql + order,
			Params: w.params, Settings: w.settings, Table: w.table}
	}
}

func (d *dbPath) parseEventRows(rows [][]string, byID map[uint64]stored) ([]sortedHit, []eventTextStart, error) {
	hits := make([]sortedHit, 0, len(rows))
	var starts []eventTextStart
	wantFields := 11
	if d.listsLast() {
		wantFields++
	}
	for _, row := range rows {
		if len(row) != wantFields {
			return nil, nil, fmt.Errorf("events: %d fields in a row, want %d", len(row), wantFields)
		}
		p := fields{row: row}
		id, line, seq, ms, flat, off := p.uint(0), p.int(1), p.uint(2), int64(p.uint(3)), p.int(8), p.uint(10)
		if p.err != nil {
			return nil, nil, fmt.Errorf("events: %w", p.err)
		}
		s, ok := byID[id]
		if !ok {
			continue
		}
		h := sortedHit{hit: hit{src: s.src, ev: dbEvent(line, ms, row[4], row[5], row[7])}, seq: seq, rank: roleRank[transcript.Role(row[4])], part: row[9],
			off: off, fileID: id}
		h.ev.Subtype = row[6]
		if d.listsLast() {
			d.unlisted = max(0, p.int(11)-len(rows))
			if p.err != nil {
				return nil, nil, fmt.Errorf("events: %w", p.err)
			}
		}
		if flat > 0 {
			starts = append(starts, eventTextStart{at: len(hits), flat: flat})
		}
		hits = append(hits, h)
	}
	return hits, starts, nil
}

func (d *dbPath) cutEventTexts(hits []sortedHit, starts []eventTextStart, width int) error {
	// Masking starts is most of the time of a long listing; each start is independent.
	cutStart := time.Now()
	cuts := make([]string, len(starts))
	cutOK := make([]bool, len(starts))
	eachParallel(len(starts), func(i int) {
		if s := starts[i]; s.flat > width {
			flat, _ := flatten(hits[s.at].ev.Text, -1)
			cuts[i], cutOK[i] = maskedCut(flat, s.flat, width)
		}
	})
	d.tracef("cuts", cutStart, len(starts))
	var long []int
	for i, s := range starts {
		if cutOK[i] {
			hits[s.at].cut = &cuts[i]
		} else {
			long = append(long, s.at)
		}
	}
	if len(long) == 0 {
		return nil
	}
	return d.wholeTexts(hits, long)
}

// listedTexts reads the texts of the shown events when their query gave none.
func (d *dbPath) listedTexts(hits []sortedHit) error {
	var starts []eventTextStart
	if err := d.eachText(hits, shownIndexes(len(hits), d.opts.max), d.opts.width > 0, func(at int, text string, flat int) {
		hits[at].ev.Text = text
		if flat > 0 {
			starts = append(starts, eventTextStart{at: at, flat: flat})
		}
	}); err != nil {
		return err
	}
	return d.cutEventTexts(hits, starts, d.opts.width)
}

// wholeTexts reads the whole text of the events at idx: masking shrank their start below the cut.
func (d *dbPath) wholeTexts(hits []sortedHit, idx []int) error {
	return d.eachText(hits, idx, false, func(at int, text string, _ int) { hits[at].ev.Text, hits[at].cut = text, nil })
}

// eachText reads the texts of the events at idx and gives them to fn one by one, with the index of the event: they are
// not held together. They are whole and flat is 0, or, with cut, as the event query gives them (eventTextSQL).
// seq tells the events of one line apart: a part of the table does not, a merge between two reads moves its rows.
func (d *dbPath) eachText(hits []sortedHit, idx []int, cut bool, fn func(at int, text string, flat int)) error {
	type rowKey struct {
		file uint64
		line int
		role transcript.Role
		seq  uint64
	}
	if len(idx) == 0 {
		return nil
	}
	var pairs strings.Builder
	pairs.WriteByte('[')
	ids := map[uint64]bool{}
	wanted := make(map[rowKey][]int, len(idx)) // a record loaded twice gives two equal events
	for i, j := range idx {
		h := &hits[j]
		if i > 0 {
			pairs.WriteByte(',')
		}
		fmt.Fprintf(&pairs, "(%d,%d)", h.fileID, h.ev.Line)
		ids[h.fileID] = true
		k := rowKey{file: h.fileID, line: h.ev.Line, role: h.ev.Role, seq: h.seq}
		wanted[k] = append(wanted[k], j)
	}
	pairs.WriteByte(']')
	start := time.Now()
	params := map[string]string{"files": chUints(slices.Sorted(maps.Keys(ids))), "pairs": pairs.String()}
	projection := "text, 0"
	if cut {
		projection = eventTextProjection(d.opts.width, params)
	}
	err := d.c.EachTSV(d.ctx, chQuery{Name: "texts", SQL: "SELECT file_id, line, role, seq, " + projection + " FROM events WHERE file_id IN {files:Array(UInt64)} " +
		"AND (file_id, line) IN {pairs:Array(Tuple(UInt64, UInt32))}", Params: params}, func(row []string) error {
		if len(row) != 6 {
			return fmt.Errorf("texts: %d fields in a row, want 6", len(row))
		}
		p := fields{row: row}
		flat := p.int(5)
		k := rowKey{file: p.uint(0), line: p.int(1), role: transcript.Role(row[2]), seq: p.uint(3)}
		if p.err != nil {
			return fmt.Errorf("texts: %w", p.err)
		}
		for _, at := range wanted[k] {
			fn(at, row[4], flat)
		}
		delete(wanted, k)
		return nil
	})
	if err != nil {
		return err
	}
	d.tracef("texts", start, len(idx))
	for _, lost := range wanted {
		return fmt.Errorf("texts: the event %s:%d is gone between two reads", hits[lost[0]].src.ID, hits[lost[0]].ev.Line)
	}
	return nil
}

// selectEvents runs a query over the events of the files the call filters.
func (d *dbPath) selectEvents(name string, build func(where) chQuery, ids []uint64, kinds []string) ([][]string, error) {
	w, err := d.where(ids, kinds)
	if err != nil {
		return nil, err
	}
	q := build(w)
	q.Name = name
	return d.query(q)
}

func msToTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// usageEventSQL keeps the events of a reply with usage: it has an id or a model. A Codex token report passes without
// them too: one loaded before the usage columns existed has none, and it must not be missed in silence.
const usageEventSQL = "(reply_id != '' OR request_id != '' OR model != '' OR (kind IN " + codexKindsSQL + " AND who = 'token_count'))"

// usageVersionSQL are the columns of one version of the usage of a reply. Within a file only the first event of a
// version decides what usageReplies counts, the rest repeat it; a reply without ids is counted at every event.
const usageVersionSQL = "model, reply_id, request_id, in_tok, out_tok, cache_read, cache_write, cache_write_5m, cache_write_1h, fast, geo"

// usageHits reads the usage of the replies from their events in the window; usageReplies counts them as it counts
// the events of the files. The usage table has one row of a reply, the event with the most output: a window that
// starts or ends between the events of a reply cannot be answered from it.
func (d *dbPath) usageHits(ids []uint64, kinds []string, byID map[uint64]stored) ([]sortedHit, error) {
	rows, err := d.selectEvents("usage", func(w where) chQuery {
		return chQuery{SQL: "SELECT file_id, usage_session = '' AS legacy, " + usageVersionSQL + ", toUnixTimestamp64Milli((min((ts, line)) AS first).1), first.2 FROM events WHERE " +
			w.sql + " AND " + usageEventSQL + " GROUP BY file_id, legacy, " + usageVersionSQL + ", if(reply_id = '' AND request_id = '', (line, seq), (0, 0))",
			Params: w.params, Settings: w.settings, Table: w.table}
	}, ids, kinds)
	if err != nil {
		return nil, err
	}
	hits := make([]sortedHit, 0, len(rows))
	for _, row := range rows {
		if len(row) != 15 {
			return nil, fmt.Errorf("usage: %d fields in a row, want 15", len(row))
		}
		p := fields{row: row}
		id, legacy, ms, line := p.uint(0), p.uint(1), int64(p.uint(13)), p.int(14)
		in, out, read, write, w5, w1 := p.uint(5), p.uint(6), p.uint(7), p.uint(8), p.uint(9), p.uint(10)
		if p.err != nil {
			return nil, fmt.Errorf("usage: %w", p.err)
		}
		if legacy != 0 {
			return nil, errors.New("usage session metadata is incomplete")
		}
		reply := &transcript.Reply{Model: row[2], ID: row[3], RequestID: row[4]}
		s, ok := byID[id]
		if !ok || reply.Model == "" && reply.ID == "" && reply.RequestID == "" {
			continue // not a file of this call, or a token report that is no call
		}
		u := price.NewUsage(int64(in), int64(out), int64(read), int64(write), int64(w5), int64(w1), row[11] == "true", row[12])
		reply.Usage = &u
		h := sortedHit{hit: hit{src: s.src, ev: dbEvent(line, ms, string(transcript.Agent), "", "")}, fileID: id}
		h.ev.Reply = reply
		hits = append(hits, h)
	}
	return hits, nil
}

// refs batches lines of each transcript and prints them in argument order.
// If a group cannot be read as a whole, resolve its lines individually.
func (d *dbPath) refs(refs []eventRef, stdout, stderr io.Writer) (int, error) {
	if d.opts.json {
		return d.rawJSONRefs(refs, stdout, stderr)
	}
	width := 0
	if d.opts.widthSet {
		width = d.opts.width
	}
	groups := make(map[string][]int)
	for i, ref := range refs {
		groups[ref.id] = append(groups[ref.id], i)
	}
	answers := make(map[int][]transcript.Event)
	for _, indexes := range groups {
		if len(indexes) < 2 {
			continue
		}
		byLine, err := d.groupEvents(refs, indexes)
		if err != nil {
			d.trace.printf("grouped REF failed, retrying individual lines: %v", err)
			continue
		}
		for _, i := range indexes {
			answers[i] = byLine[refs[i].line]
		}
	}
	code := 0
	empty := make(emptyLines)
	for i, ref := range refs {
		var result int
		if events, ok := answers[i]; ok {
			result = printRef(ref, width, events, stdout, empty)
		} else {
			var err error
			if result, err = d.showRef(ref, width, stdout, stderr, empty); err != nil {
				return 0, err // the call prints nothing then: runOutput
			}
		}
		code = max(code, result)
		if group := groups[ref.id]; group[len(group)-1] == i {
			empty.print(stdout, ref.id)
		}
	}
	return code, nil
}

func (d *dbPath) rawJSONRefs(refs []eventRef, stdout, stderr io.Writer) (int, error) {
	wanted := make(map[[2]uint64]bool, len(refs))
	files := make(map[uint64]*dbFile)
	sources := make(map[uint64]source)
	for _, ref := range refs {
		src, file, err := d.groupSource(ref)
		if err != nil {
			return 0, err
		}
		if file == nil || file.id == 0 {
			return 0, transcript.ErrEventQuery
		}
		if err := d.checkDBOnlyFile(file, src.ID); err != nil {
			return 0, err
		}
		wanted[[2]uint64{file.id, uint64(ref.line)}] = true
		files[file.id] = file
		sources[file.id] = src
	}
	inDB := make([]stored, 0, len(files))
	for id, file := range files {
		inDB = append(inDB, stored{src: sources[id], file: file})
	}
	if d.opts.raw != "" {
		table, err := d.readRawLines(inDB)
		if err != nil {
			return 0, err
		}
		d.rawLines = table
	}
	d.opts.max = 0 // of all the events of the files, those of the lines asked for are picked here
	hits, err := d.storedHits(inDB)
	if err != nil {
		return 0, err
	}
	selected := make([]hit, 0, len(hits))
	for i := range hits {
		file := d.files[hits[i].src.Path]
		if file != nil && wanted[[2]uint64{file.id, uint64(hits[i].ev.Line)}] {
			selected = append(selected, hits[i].hit)
		}
	}
	return d.writeRawJSON(rawRefsForHits(eachHit(selected), d.files), stdout, stderr)
}

func rawRefsForHits(hits iter.Seq[*hit], files map[string]*dbFile) []rawRef {
	seen := map[[2]uint64]bool{}
	var ordered []rawRef
	for hit := range hits {
		file := files[hit.src.Path]
		if file == nil {
			continue
		}
		key := [2]uint64{file.id, uint64(hit.ev.Line)}
		if !seen[key] {
			seen[key] = true
			ordered = append(ordered, rawRef{fileID: file.id, line: hit.ev.Line})
		}
	}
	return ordered
}

// rawJSONSQL reads the raw lines of the wanted references in their order. The IN over the primary key lets
// ClickHouse read only the granules of those lines: a join alone reads the whole raw table.
const rawJSONSQL = "SELECT raw.file_id, raw.line, raw.raw FROM raw INNER JOIN raw_json_wanted AS wanted USING (file_id, line) " +
	"WHERE (raw.file_id, raw.line) IN (SELECT file_id, line FROM raw_json_wanted) ORDER BY wanted.ord"

func (d *dbPath) writeRawJSON(refs []rawRef, stdout, stderr io.Writer) (int, error) {
	if len(refs) == 0 {
		return exitNone, nil
	}
	var wanted strings.Builder
	for i, ref := range refs {
		fmt.Fprintf(&wanted, "%d\t%d\t%d\n", ref.fileID, ref.line, i)
	}
	table := &transcriptdb.Table{Name: "raw_json_wanted", Columns: "file_id UInt64, line UInt32, ord UInt32", TSV: wanted.String()}
	q := chQuery{Name: "raw-json", Table: table, SQL: rawJSONSQL, Settings: rawSettings}
	badJSON := 0
	rows, written := 0, 0
	var writeErr error
	err := d.c.EachTSV(d.ctx, q, func(row []string) error {
		rows++
		if len(row) != 3 {
			return fmt.Errorf("raw-json: %d fields in a row, want 3", len(row))
		}
		line, err := strconv.Atoi(row[1])
		if err != nil {
			return fmt.Errorf("raw-json: invalid line %q", row[1])
		}
		masked, err := maskJSONLine(row[2])
		if err != nil {
			if errors.Is(err, errInvalidRawJSON) {
				badJSON++
				return nil
			}
			return fmt.Errorf("mask raw JSON line %d: %w", line, err)
		}
		if _, writeErr = fmt.Fprintln(stdout, masked); writeErr != nil {
			return fmt.Errorf("write raw JSON line: %w", writeErr)
		}
		written++
		return nil
	})
	if writeErr != nil { // not a refusal of the database
		fmt.Fprintf(stderr, "tl: write output: %v\n", writeErr)
		return exitRead, nil
	}
	if err != nil {
		if written > 0 && errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintln(stderr, "tl: JSON output is incomplete: deadline exceeded; narrow the request with --since or --max")
			return exitRead, nil
		}
		return 0, err
	}
	if badJSON > 0 {
		fmt.Fprintf(stderr, "tl: %d строк не JSON\n", badJSON)
	}
	if rows == 0 {
		return exitNone, nil
	}
	return 0, nil
}

// groupEvents reads the lines of several refs to one transcript in a single query; an error sends each ref to showRef.
func (d *dbPath) groupEvents(refs []eventRef, indexes []int) (map[int][]transcript.Event, error) {
	src, file, err := d.groupSource(refs[indexes[0]])
	if err != nil {
		return nil, err
	}
	if file == nil || file.id == 0 {
		return nil, transcript.ErrEventQuery
	}
	limit := min(file.lines, file.evLines)
	lines := make([]int, 0, len(indexes))
	var tailRefs []eventRef
	for _, i := range indexes {
		if refs[i].line < 1 || refs[i].line > limit {
			if refs[i].line > file.evLines {
				tailRefs = append(tailRefs, refs[i])
				continue
			}
			return nil, transcript.ErrEventQuery
		}
		lines = append(lines, refs[i].line)
	}
	if len(tailRefs) != 0 {
		tail, handled := d.dbOnlyLiveTail(tailRefs)
		if handled && tail.err != nil {
			return nil, tail.err
		}
		return nil, transcript.ErrEventQuery
	}
	if err := d.checkDBOnlyFile(file, src.ID); err != nil {
		return nil, err
	}
	if transcriptdb.IsCodexKind(file.kind) {
		byLine, err := transcript.CodexEventsAtLinesFromDB(d.ctx, d.c, file.id, lines, uint32(file.lines), true)
		return byLine, err
	}
	byLine, err := transcript.EventsAtLinesFromDB(d.ctx, d.c, file.id, lines)
	return byLine, err
}

// fileAt is the loaded file at path, also under another spelling of the same path; the lowest id keeps the pick stable.
func (d *dbPath) fileAt(path string) *dbFile {
	if file := d.files[path]; file != nil || path == "" {
		return file
	}
	var file *dbFile
	for _, candidate := range d.files {
		if filepath.Clean(candidate.path) == filepath.Clean(path) && (file == nil || candidate.id < file.id) {
			file = candidate
		}
	}
	return file
}

func (d *dbPath) refSource(ref eventRef, name string) (transcript.Source, error) {
	id := strings.TrimPrefix(ref.id, idPrefix)
	var match *dbFile
	if fullClaudeSessionID(id) {
		for _, file := range d.files {
			if filepath.Base(file.path) != id+".jsonl" || transcriptdb.IsCodexKind(file.kind) ||
				strings.Contains(filepath.ToSlash(file.path), "/subagents/") {
				continue
			}
			if match == nil || file.mtime.After(match.mtime) ||
				(file.mtime.Equal(match.mtime) && file.id > match.id) {
				match = file
			}
		}
	}
	if match == nil && looksLikeSessionID(id) {
		// regular files first; an external rollout by the UUID in its name only when none matches
		var ambiguous bool
		match, ambiguous = d.uniqueRefFile(func(f *dbFile) bool {
			return f.kind != transcriptdb.KindCodexExt && strings.HasPrefix(f.session, id)
		})
		if match == nil && !ambiguous {
			match, ambiguous = d.uniqueRefFile(func(f *dbFile) bool {
				return f.kind == transcriptdb.KindCodexExt && strings.HasPrefix(transcript.FindSessionID(filepath.Base(f.path)), id)
			})
		}
		if ambiguous {
			src, _, _, err := d.findEvents(name)
			return src, err
		}
	}
	if match != nil {
		return transcript.Source{Path: match.path, ID: match.session, ParentID: match.parent, Description: match.desc}, nil
	}
	src, _, _, err := d.findEvents(name)
	return src, err
}

// groupSource is the transcript a group of refs is read from. A Codex rollout is the one the single-line lookup
// picks, which matches it also by its file name: refSource sees only the session prefix, and a group answers from
// the file each of its lines would come from. Any other kind keeps refSource.
func (d *dbPath) groupSource(ref eventRef) (transcript.Source, *dbFile, error) {
	src, err := d.refSource(ref, refName(ref, d.e.home))
	file := d.fileAt(src.Path)
	if err == nil && file != nil && !transcriptdb.IsCodexKind(file.kind) {
		return src, file, nil
	}
	roots, files := d.eventLookupInput()
	resolved, _, lookupErr := transcript.ResolveEventInFiles(d.lineRef(ref), roots, files, transcript.EventLookupOptions{DatabaseOnly: true})
	if lookupErr == nil {
		if picked := d.fileAt(resolved.Path); picked != nil && transcriptdb.IsCodexKind(picked.kind) {
			return resolved, picked, nil
		}
	}
	if err == nil {
		err = transcript.ErrEventQuery
	}
	return src, nil, err
}

// eventLookupInput is the roots and the loaded files findEvents resolves a reference against.
func (d *dbPath) eventLookupInput() (transcript.EventRoots, []transcriptdb.File) {
	roots := transcript.EventRoots{Home: d.e.home}
	files := make([]transcriptdb.File, 0, len(d.files))
	for _, path := range slices.Sorted(maps.Keys(d.files)) {
		f := d.files[path]
		files = append(files, newTranscriptDBFile(f.id, path, f.kind, f.session, f.parent, f.desc, f.lines, f.evLines, uint8(f.dirty), f.ingested, f.size))
	}
	return roots, files
}

// uniqueRefFile is the one loaded file that matches; ambiguous when more than one does.
func (d *dbPath) uniqueRefFile(matches func(*dbFile) bool) (match *dbFile, ambiguous bool) {
	for _, file := range d.files {
		if !matches(file) {
			continue
		}
		if match != nil {
			return nil, true
		}
		match = file
	}
	return match, false
}

func refName(ref eventRef, home string) string {
	if after, ok := strings.CutPrefix(ref.id, idPrefix); ok {
		return after
	}
	if looksLikeSessionID(ref.id) {
		return idPrefix + ref.id
	}
	return transcript.RefName(ref.id, home)
}

// lineRef spells one line of ref the way the single-line lookup reads it.
func (d *dbPath) lineRef(ref eventRef) string {
	if strings.HasPrefix(ref.id, idPrefix) {
		return fmt.Sprintf("%s:%d", ref.id, ref.line)
	}
	if looksLikeSessionID(ref.id) {
		return fmt.Sprintf("%s%s:%d", idPrefix, ref.id, ref.line)
	}
	return fmt.Sprintf("%s:%d", transcript.RefName(ref.id, d.e.home), ref.line)
}

func (d *dbPath) showRef(ref eventRef, width int, w, stderr io.Writer, empty emptyLines) (int, error) {
	src, _, events, err := d.findEvents(d.lineRef(ref))
	if errors.Is(err, transcript.ErrEventQuery) {
		if tail, ok := d.dbOnlyLiveTail([]eventRef{ref}); ok {
			if tail.err != nil {
				return 0, fmt.Errorf("REF %s:%d: live tail: %w", ref.id, ref.line, tail.err)
			}
			if !tail.present[ref.line] {
				return 0, fmt.Errorf("REF %s:%d: live tail: no line %d in transcript (last line %d)", ref.id, ref.line, ref.line, tail.lastLine)
			}
			return printRef(ref, width, tail.events[ref.line], w, empty), nil
		}
	}
	if dirtyErr := d.checkDBOnlyFile(d.fileAt(src.Path), src.ID); dirtyErr != nil {
		return 0, dirtyErr
	}
	if err != nil {
		if errors.Is(err, transcript.ErrEventQuery) || errors.Is(err, errLiveSessionNotLoaded) || errors.Is(err, transcript.ErrTranscriptIDNotInDatabase) {
			return 0, fmt.Errorf("REF %s:%d: %w", ref.id, ref.line, err)
		}
		fmt.Fprintf(stderr, "tl: %v\n", err)
		return failureCode(err), nil
	}
	return printRef(ref, width, events, w, empty), nil
}

// dbOnlyLiveTail reads all requested lines beyond the database boundary in one pass for a full, exactly live Claude session ID.
func (d *dbPath) dbOnlyLiveTail(refs []eventRef) (*dbOnlyTailRead, bool) {
	id, wanted, ok := dbOnlyTailRequest(refs)
	if !ok {
		return nil, false
	}
	alive, err := d.dbOnlySessionAlive(id)
	if err != nil {
		return &dbOnlyTailRead{err: fmt.Errorf("live sessions: %w", err)}, true
	}
	if !alive {
		return nil, false
	}
	ref := eventRef{id: id, line: refs[0].line}
	src, err := d.refSource(ref, refName(ref, d.e.home))
	if err != nil {
		return &dbOnlyTailRead{err: err}, true
	}
	file := d.fileAt(src.Path)
	if file == nil || file.id == 0 || transcriptdb.IsCodexKind(file.kind) {
		return nil, false
	}
	for line := range wanted {
		if line <= file.evLines {
			delete(wanted, line)
		}
	}
	if len(wanted) == 0 {
		return nil, false
	}
	return d.readDBOnlyTail(file, wanted), true
}

func dbOnlyTailRequest(refs []eventRef) (string, map[int]bool, bool) {
	if len(refs) == 0 || !fullClaudeSessionID(refs[0].id) {
		return "", nil, false
	}
	id := refs[0].id
	wanted := make(map[int]bool, len(refs))
	for _, ref := range refs {
		if ref.id != id || ref.line < 1 {
			return "", nil, false
		}
		wanted[ref.line] = true
	}
	return id, wanted, true
}

func (d *dbPath) dbOnlySessionAlive(id string) (bool, error) {
	alive, err := session.ForHome(d.e.home).Alive()
	if err != nil {
		return false, err
	}
	for i := range alive {
		if alive[i].SessionID == id {
			return true, nil
		}
	}
	return false, nil
}

func (d *dbPath) readDBOnlyTail(file *dbFile, wanted map[int]bool) *dbOnlyTailRead {
	if d.tailReads == nil {
		d.tailReads = make(map[string]*dbOnlyTailRead)
	}
	if cached := d.tailReads[file.path]; cached != nil {
		complete := true
		for line := range wanted {
			if _, queried := cached.present[line]; !queried && cached.err == nil {
				complete = false
				break
			}
		}
		if complete {
			return cached
		}
	}
	read := &dbOnlyTailRead{events: make(map[int][]transcript.Event), present: make(map[int]bool)}
	f, err := os.Open(file.path)
	if err != nil {
		read.err = fmt.Errorf("open transcript: %w", err)
		d.tailReads[file.path] = read
		return read
	}
	counted := &physicalLineReader{r: f}
	_, read.err = transcript.ReadReader(file.path, counted, nil, func(ev transcript.Event) {
		if wanted[ev.Line] {
			read.events[ev.Line] = append(read.events[ev.Line], ev)
		}
	})
	read.lastLine = counted.lines()
	for line := range wanted {
		read.present[line] = line <= read.lastLine
	}
	if closeErr := f.Close(); read.err == nil && closeErr != nil {
		read.err = closeErr
	}
	d.tailReads[file.path] = read
	return read
}

func fullClaudeSessionID(id string) bool {
	if len(id) != 36 || !looksLikeSessionID(id) {
		return false
	}
	for i := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if id[i] != '-' {
				return false
			}
		} else if (id[i] < '0' || id[i] > '9') && (id[i] < 'a' || id[i] > 'f') {
			return false
		}
	}
	return true
}

func unknownDBRefID(ref eventRef, home string) error {
	id := strings.TrimPrefix(ref.id, idPrefix)
	if looksLikeSessionID(id) || strings.HasSuffix(id, ".jsonl") || strings.ContainsRune(id, filepath.Separator) {
		return nil
	}
	live, err := liveSessionNames(home)
	if err != nil {
		return readError{fmt.Errorf("live sessions: %w", err)}
	}
	if live[id] || live[ref.id] {
		return nil
	}
	return fmt.Errorf("%q: %w", id, transcript.ErrTranscriptIDNotInDatabase)
}

func (d *dbPath) findEvents(ref string) (transcript.Source, int, []transcript.Event, error) {
	refs, parseErr := splitRefs([]string{ref})
	if parseErr == nil && len(refs) == 1 && fullClaudeSessionID(strings.TrimPrefix(refs[0].id, idPrefix)) {
		src, sourceErr := d.refSource(refs[0], refName(refs[0], d.e.home))
		if sourceErr != nil {
			return src, refs[0].line, nil, sourceErr
		}
		file := d.fileAt(src.Path)
		if file != nil && file.kind == "claude" && filepath.Base(file.path) == strings.TrimPrefix(refs[0].id, idPrefix)+".jsonl" {
			if file.id == 0 {
				return src, refs[0].line, nil, transcript.ErrEventQuery
			}
			if refs[0].line < 1 || refs[0].line > file.evLines {
				return src, refs[0].line, nil, transcript.ErrEventQuery
			}
			byLine, queryErr := transcript.EventsAtLinesFromDB(d.ctx, d.c, file.id, []int{refs[0].line})
			if queryErr != nil {
				return src, refs[0].line, nil, queryErr
			}
			return src, refs[0].line, byLine[refs[0].line], nil
		}
		// Codex references need call context from stored raw lines.
	}
	roots, files := d.eventLookupInput()
	src, line, events, err := transcript.FindEventsInFiles(d.ctx, ref, roots, files, d.c, transcript.EventLookupOptions{DatabaseOnly: true})
	if errors.Is(err, transcript.ErrLiveSessionNotInCandidates) {
		err = fmt.Errorf("%w: %q", errLiveSessionNotLoaded, ref)
	}
	return src, line, events, err
}

// printRef prints the events of one line in full, the way showRef does. A line without events goes to empty.
func printRef(line eventRef, width int, found []transcript.Event, w io.Writer, empty emptyLines) int {
	ref := strings.TrimPrefix(line.id, idPrefix)
	if len(found) == 0 {
		empty.add(line)
		return exitNone
	}
	for i := range found {
		ev := &found[i]
		who := ""
		if ev.Who != "" {
			who = " " + ev.Who
		}
		text := maskEventText(ev.Shown())
		if width > 0 && len([]rune(text)) > width {
			text = maskedShort(text, width)
		}
		fmt.Fprintf(w, "--- %s %s:%d %s%s\n%s\n", ev.Time.Local().Format("02.01.2006 15:04:05 MST"), ref, ev.Line, ev.Role, who, text)
	}
	return 0
}

// rolesKeptForever tells whether every role the search asks for is one the loader keeps past the event retention
// in transcripts of this kind; a search without a role filter asks for all of them.
func rolesKeptForever(opts options, kind string) bool {
	asked := 0
	for role, on := range opts.roles {
		if !on {
			continue
		}
		if !transcript.EventKeptForever(kind, role) {
			return false
		}
		asked++
	}
	return asked > 0
}
