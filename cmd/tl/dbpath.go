package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiseeq/akit/price"
	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
	"github.com/aiseeq/akit/transcriptdb"
)

// The database path answers only from the tables the transcript loader fills — files, events and raw.

// db is the default TL_BACKEND.
const (
	backendFiles  = string(transcriptdb.Files)
	backendDB     = string(transcriptdb.DB)
	backendDBOnly = "db-only"
)

// dbQueryTimeout bounds one call through the database; past it the call reads the files.
const dbQueryTimeout = 60 * time.Second
const dbFileStartBatchSize = 3000

var errLiveSessionNotLoaded = errors.New("live session is not loaded in the database")
var errNonRegularTranscript = transcript.ErrNonRegularTranscript

// filesTimeout bounds the first query, the list of files: it takes well under a second, so a server that hangs
// sends the call to the files in seconds rather than at dbQueryTimeout.
var filesTimeout = 10 * time.Second

// rawSettings is the profile of a search in the raw lines: lines of json reach megabytes, and with the default
// block of 65536 rows each of the 8 threads holds blocks of hundreds of megabytes and the query passes the 2 GiB
// limit; blocks of 1024 rows or 16 MB keep it under 200 MiB.
var rawSettings = url.Values{"max_threads": {"8"}, "max_block_size": {"1024"}, "preferred_block_size_bytes": {"16000000"}}

// dbForm reports whether this form is implemented by the database path.
func dbForm(opts options) bool {
	return !opts.version && !(opts.usage && opts.context > 0)
}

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
	agentID string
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
	bad         int       // lines the loader could not parse
	dirty       int       // the loader is still ingesting this transcript
}

const (
	filesIngestedField   = 16
	filesSizeField       = 17
	filesStartLinesField = 19
)

type dbPath struct {
	c             *chClient
	ctx           context.Context
	opts          options
	e             env
	f             *filter
	files         map[string]*dbFile
	filesByID     map[uint64]*dbFile
	lookup        *transcript.EventResolver
	answerSources []source
	// rawLines are the lines --raw matched, read once a call: the queries over the events get them as a table.
	rawLines         *transcriptdb.Table
	trace            io.Writer
	waitQueryTest    func(chQuery) ([][]string, error)
	waitReadAll      bool // a failed completion comparison requires the lines, including transcripts the event index missed
	waitStderr       io.Writer
	waitDirtyMu      sync.Mutex
	waitDirtySeen    map[string]bool
	deferDirtyNotice bool // waitSources resolves names but does not choose the snapshot that answers the call
	// traceMu keeps the trace lines of the queries that run at once whole.
	traceMu sync.Mutex
}

type dbOnlyTailRead struct {
	file     *dbFile
	events   map[int][]transcript.Event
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

// runDB answers the call through the database into stdout and stderr; an error means no answer was printed and
// the caller reads the files.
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
	ctx, cancel := context.WithTimeout(ctx, dbQueryTimeout)
	defer cancel()
	d := &dbPath{c: c, ctx: ctx, opts: opts, e: e, trace: e.dbTrace, waitStderr: stderr}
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
		if e.collect != nil {
			e.collect.filled = true
		}
		code, err := d.refs(refs, stdout, stderr)
		d.captureAnswerLimits()
		return code, err
	}
	start := time.Now()
	sources, err := d.resolve()
	if err != nil {
		return 0, err
	}
	if err := d.checkDBOnlyDirty(sources); err != nil {
		return 0, err
	}
	if e.collect != nil {
		d.answerSources = sources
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
	start = time.Now()
	res, err := d.result(sources)
	if err != nil {
		return 0, err
	}
	d.tracef("result", start, len(res.hits))
	if e.collect != nil {
		e.collect.res, e.collect.filled = &res, true
		d.captureAnswerLimits()
	}
	start = time.Now()
	defer d.tracef("report", start, len(res.hits))
	if opts.usage {
		return reportUsage(res, sources, opts, e, stdout), nil
	}
	return report(res, opts, e, stdout), nil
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

func (d *dbPath) captureAnswerLimits() {
	if d.e.collect == nil {
		return
	}
	limits := make(map[string]int)
	for _, src := range d.answerSources {
		if f := d.files[src.Path]; f != nil {
			limits[src.Path] = f.evLines
		}
	}
	add := func(h hit) {
		if f := d.files[h.src.Path]; f != nil {
			limits[h.src.Path] = f.evLines
		}
	}
	if d.e.collect.res != nil {
		for i := range d.e.collect.res.hits {
			add(d.e.collect.res.hits[i])
		}
	}
	for i := range d.e.collect.refs {
		add(d.e.collect.refs[i])
	}
	d.e.collect.limits = limits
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
	if d.trace != nil {
		d.traceMu.Lock()
		defer d.traceMu.Unlock()
		fmt.Fprintf(d.trace, "tl: db %s: %d ms, %d\n", what, time.Since(start).Milliseconds(), n)
	}
}

// checkDBOnlyDirty applies the same loaded boundary and warning as the wait reader to every ordinary DB-only form.
func (d *dbPath) checkDBOnlyDirty(sources []source) error {
	if d.e.backend != backendDBOnly {
		return nil
	}
	for _, src := range sources {
		f := d.files[src.Path]
		if f == nil || f.dirty == 0 {
			continue
		}
		if err := d.checkDBOnlyFile(f, src.ID); err != nil {
			return err
		}
	}
	return nil
}

func (d *dbPath) checkDBOnlyFile(f *dbFile, id string) error {
	if d.e.backend != backendDBOnly || f == nil {
		return nil
	}
	row := newTranscriptDBFile(f.id, f.path, f.kind, f.session, f.parent, f.desc, f.lines, f.evLines, uint8(f.dirty), f.ingested, f.size)
	return d.noteDBOnlyDirty(row, id)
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

// loadedEventLineParams returns event-line boundaries for database-only queries. Other backends keep their prior
// query shape and behavior.
func (d *dbPath) loadedEventLineParams(ids []uint64) ([]uint64, bool) {
	if d.e.backend != backendDBOnly {
		return nil, false
	}
	return d.snapshotLineParams(ids, true), true
}

func newTranscriptDBFile(id uint64, path, kind, session, parent, description string, lines, evLines int, dirty uint8, ingested, size uint64) transcriptdb.File {
	return transcriptdb.File{ID: id, Path: path, Kind: kind, Session: session, Parent: parent, Description: description,
		Lines: uint32(lines), EvLines: uint32(evLines), Dirty: dirty, Ingested: ingested, Size: size}
}

// noteDBOnlyDirty is shared by wait and ordinary database forms. Lines is the trusted boundary of an in-progress load.
func (d *dbPath) noteDBOnlyDirty(row transcriptdb.File, id string) error {
	if d.deferDirtyNotice {
		return nil
	}
	if err := d.validateDBOnlyDirty(row); err != nil {
		return err
	}
	if row.Dirty == 0 {
		return nil
	}
	d.waitDirtyMu.Lock()
	defer d.waitDirtyMu.Unlock()
	if d.waitDirtySeen == nil {
		d.waitDirtySeen = make(map[string]bool)
	}
	if !d.waitDirtySeen[row.Path] {
		d.waitDirtySeen[row.Path] = true
		if d.waitStderr != nil {
			fmt.Fprintf(d.waitStderr, "%s: догружается, учтено строк %d\n", id, row.Lines)
		}
	}
	return nil
}

func (d *dbPath) validateDBOnlyDirty(row transcriptdb.File) error {
	if row.Dirty != 0 && row.Lines == 0 {
		return fmt.Errorf("transcript is loaded in part (dirty=%d, ingested=%d, size=%d, lines=%d, ev_lines=%d)",
			row.Dirty, row.Ingested, row.Size, row.Lines, row.EvLines)
	}
	return nil
}

func (d *dbPath) query(q chQuery) ([][]string, error) { return d.queryIn(d.ctx, q) }

func (d *dbPath) queryIn(ctx context.Context, q chQuery) ([][]string, error) {
	start := time.Now()
	rows, err := d.c.SelectTSV(ctx, q)
	if d.trace != nil {
		d.traceMu.Lock()
		defer d.traceMu.Unlock()
		fmt.Fprintf(d.trace, "tl: db %s %d ms, %d rows, err %v\n", q.Name, time.Since(start).Milliseconds(), len(rows), err)
	}
	return rows, err
}

func (d *dbPath) loadFiles() error {
	ctx, cancel := context.WithTimeout(d.ctx, filesTimeout)
	defer cancel()
	where, err := d.filePredicate()
	if err != nil {
		return err
	}
	ask := func(starts string) ([][]string, error) {
		return d.queryIn(ctx, chQuery{Name: "files", SQL: "SELECT file_id, path, name, description, lines, ev_lines, " +
			"intDiv(ver, 1000000), bad, toUnixTimestamp64Milli(toDateTime64(mtime, 3, 'UTC')), " +
			"toUnixTimestamp64Milli(first_ts), session, parent, kind, project, cwd, dirty, ingested, size, " + starts +
			", agent_id, agent_type, parent_agent_id, tool_use_id, is_fork FROM files FINAL WHERE " + where.sql,
			Params: where.params})
	}
	rows, err := ask("toUnixTimestamp64Milli(start_ts), start_lines")
	// a table the loader has not migrated yet: every row is one loaded before the start columns
	if server := (*chServerError)(nil); errors.As(err, &server) && server.UnknownColumn() {
		rows, err = ask("0, 0")
	}
	if err != nil {
		return err
	}
	d.lookup = nil
	d.files = make(map[string]*dbFile, len(rows))
	d.filesByID = make(map[uint64]*dbFile, len(rows))
	for _, row := range rows {
		if len(row) != 25 {
			return fmt.Errorf("files: %d fields in a row, want 25", len(row))
		}
		p := fields{row: row}
		f := &dbFile{id: p.uint(0), path: row[1], name: row[2], desc: row[3], lines: p.int(4), evLines: p.int(5),
			loaded: time.UnixMilli(int64(p.uint(6))), bad: p.int(7), mtime: time.UnixMilli(int64(p.uint(8))),
			session: row[10], parent: row[11], kind: row[12], project: row[13], cwd: row[14], dirty: p.int(15),
			agentID: row[20], agent: transcript.AgentMeta{Type: row[21], ParentAgent: row[22], ToolUseID: row[23], Fork: row[24] == "true"},
			ingested: p.uint(filesIngestedField), size: p.uint(filesSizeField), startLines: p.int(filesStartLinesField)}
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
	if d.e.backend == backendDBOnly {
		lines := d.snapshotLineParams(ids, false)
		params["file_lines"] = chUints(lines)
		sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0))"
	}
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
		w.params["project"] = d.opts.project
		conds = append(conds, "((kind IN "+codexKindsSQL+" AND (position(path, {project:String}) > 0 OR position(cwd, {project:String}) > 0)) OR (kind NOT IN "+codexKindsSQL+" AND (position(path, {project:String}) > 0 OR position(project, {project:String}) > 0)) )")
	}
	w.sql = strings.Join(conds, " AND ")
	return w
}

func (d *dbPath) sessionFilePredicate() (where, error) {
	refs, err := splitRefs(d.opts.args)
	if err != nil {
		return where{}, err
	}
	args := sessionArgs(d.opts.args, refs)
	if len(args) == 0 && d.e.sessionID != "" {
		args = []string{d.e.sessionID}
	}
	if len(args) == 0 {
		return where{sql: "0"}, nil
	}
	find, params := d.resolver().FilesWhere(args)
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
	current := len(args) == 0
	if current {
		if d.e.sessionID == "" {
			return nil, errors.New("no SESSION and not inside a Claude Code session; name one or use --all")
		}
		args = []string{d.e.sessionID}
	}
	var out []source
	for _, arg := range args {
		path, err := d.find(arg)
		if err != nil {
			return nil, err
		}
		if current {
			d.e.collect.pinCurrent(arg, path)
		} else {
			d.e.collect.pin(arg, d.e.home, path)
		}
		f := d.files[path]
		if f == nil {
			return nil, fmt.Errorf("resolved path %s is missing from files", path)
		}
		src := d.source(f)
		out = append(out, src)
		if d.opts.subagents {
			subs, err := d.subagentSources(path, src)
			if err != nil {
				return nil, err
			}
			if len(subs) == 0 {
				// A child on disk that is not loaded yet keeps stored children out, as transcript.SubSources would list it.
				onDisk, err := filepath.Glob(strings.TrimSuffix(path, ".jsonl") + "/subagents/agent-*.jsonl")
				if err != nil {
					return nil, fmt.Errorf("list subagents for %s: %w", path, err)
				}
				if len(onDisk) == 0 {
					subs = d.dbSubSources(path)
				}
			}
			out = append(out, subs...)
		}
	}
	return out, nil
}

// dbSubSources returns stored children only when the parent has no subagent files on disk.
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
		id := f.agentID
		if id == "" {
			id = transcript.SubAgentID(f.path)
		}
		if id != "" {
			src.ID = id[:min(8, len(id))]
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
	return strings.Contains(f.path, d.opts.project) || strings.Contains(f.project, d.opts.project)
}

func newDBResolver(home string) *transcript.EventResolver {
	return transcript.NewEventResolver(transcript.EventRoots{Home: home, DatabaseSemantics: true, RequireLiveCandidate: true})
}

func (d *dbPath) resolver() *transcript.EventResolver {
	if d.e.resolver == nil {
		d.e.resolver = newDBResolver(d.e.home)
	}
	return d.e.resolver
}

func (d *dbPath) resolveSource(arg string, line int) (source, error) {
	if d.lookup == nil {
		files := make([]transcriptdb.File, 0, len(d.files))
		for path, f := range d.files {
			file := newTranscriptDBFile(f.id, path, f.kind, f.session, f.parent, f.desc, f.lines, f.evLines, uint8(f.dirty), f.ingested, f.size)
			file.MTimeMS = f.mtime.UnixMilli()
			files = append(files, file)
		}
		d.lookup = d.resolver().WithFiles(files, d.e.backend == backendDBOnly)
	}
	src, err := d.lookup.ResolveLine(arg, line)
	if errors.Is(err, transcript.ErrLiveSessionNotInCandidates) {
		return source{}, fmt.Errorf("%w: %q", errLiveSessionNotLoaded, arg)
	}
	return src, err
}

func unknownSession(err error) error {
	return fmt.Errorf("unknown SESSION; use a session id, live session name, path, or REF (id:line, id:a-b, id:a..b, id:a,b,c): %w", err)
}

func (d *dbPath) find(arg string) (string, error) {
	src, err := d.resolveSource(arg, 0)
	if d.e.usesDB() && (errors.Is(err, transcript.ErrTranscriptIDNotInDatabase) || errors.Is(err, transcript.ErrInvalidSession)) {
		return "", unknownSession(err)
	}
	return src.Path, err
}

// linkNames includes files outside this call's project and time window: short links
// must be unique in the same full search area as the file backend.
func (d *dbPath) linkNames() ([]string, error) {
	// codex-ext is outside the search area of the files (transcriptPatterns): its links are paths on both
	rows, err := d.query(chQuery{Name: "link_names", SQL: "SELECT path, session, kind FROM files FINAL WHERE kind != '" + transcriptdb.KindCodexExt + "'"})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		if len(row) != 3 {
			return nil, fmt.Errorf("link names: %d fields in a row, want 3", len(row))
		}
		names = append(names, row[0])
	}
	sort.Strings(names)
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
}

func (d *dbPath) where(ids []uint64, kinds []string) (where, error) {
	return d.whereOptions(d.opts, ids, kinds)
}

func (d *dbPath) whereOptions(opts options, ids []uint64, kinds []string) (where, error) {
	w := where{params: map[string]string{}, settings: url.Values{}}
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
	if evLines, ok := d.loadedEventLineParams(ids); ok {
		w.params["ev_lines"] = chUints(evLines)
		conds = append(conds, "line <= transform(file_id, {files:Array(UInt64)}, {ev_lines:Array(UInt64)}, toUInt64(0))")
	}
	filter, err := eventFilter(opts, w.params)
	if err != nil {
		return w, err
	}
	conds = append(conds, filter...)
	if opts.raw != "" {
		// the events of the matched lines are read with the same small blocks as the raw lines: their texts are long
		conds = append(conds, rawLinesSQL)
		w.table = d.rawLines
		maps.Copy(w.settings, rawSettings)
	}
	w.sql = strings.Join(conds, " AND ")
	return w, nil
}

func (d *dbPath) selectContextEvents(name string, build func(where) chQuery, ids []uint64, kinds []string) ([][]string, error) {
	// Neighbours are drawn from the same role and time window as the file scanner, before grep is applied,
	// but only for files that have a matching event.
	if len(ids) == 0 {
		return nil, nil
	}
	opts := d.opts
	opts.grep = ""
	w, err := d.whereOptions(opts, ids, kinds)
	if err != nil {
		return nil, err
	}
	q := build(w)
	q.Name = "events-context-" + name
	return d.query(q)
}

// rawLinesSQL keeps the events of the lines of rawLines, the table raw_lines: a row of a file and its lines.
const (
	rawLinesSQL     = "(file_id, line) IN (SELECT file_id, arrayJoin(lines) FROM raw_lines)"
	rawLinesTable   = "raw_lines"
	rawLinesColumns = "file_id UInt64, lines Array(UInt32)"
)

// readRawLines reads the raw lines of the files once and returns the lines --raw matched as a table to send with the
// queries over the events: raw has no text index, so a pass over it costs far more than sending the numbers, a few
// bytes a line even when a common word matches most of them. No match is a table without rows.
func (d *dbPath) readRawLines(inDB []stored) (*transcriptdb.Table, error) {
	cond, params, err := rawCondition(d.opts.raw)
	if err != nil {
		return nil, err
	}
	ids := make([]uint64, len(inDB))
	for i, s := range inDB {
		ids[i] = s.file.id
	}
	params["files"] = chUints(ids)
	sql := "SELECT file_id, groupArray(line) FROM raw WHERE file_id IN {files:Array(UInt64)} AND " + cond
	if d.e.backend == backendDBOnly {
		lines := d.snapshotLineParams(ids, false)
		params["file_lines"] = chUints(lines)
		sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0))"
	}
	rows, err := d.query(chQuery{Name: "raw-lines", SQL: sql + " GROUP BY file_id", Params: params, Settings: rawSettings})
	if err != nil {
		return nil, err
	}
	var tsv strings.Builder
	for _, row := range rows {
		if len(row) != 2 {
			return nil, fmt.Errorf("raw-lines: %d fields in a row, want 2", len(row))
		}
		tsv.WriteString(row[0] + "\t" + row[1] + "\n")
	}
	return &transcriptdb.Table{Name: rawLinesTable, Columns: rawLinesColumns, TSV: tsv.String()}, nil
}

// eventFilter is the conditions of --since, --until and --grep over the events table; their parameters go to params.
func eventFilter(opts options, params map[string]string) ([]string, error) {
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
		cond, grepParams, err := grepCondition(opts.grep)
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

// result is scan of the file path from the database: the events of the sources in the window, sorted the same
// way, with the link ids and names of the sources.
func (d *dbPath) result(sources []source) (result, error) {
	// The link ids and the events do not depend on each other: the ids are worked out while the server answers.
	links := make(chan result, 1)
	var linkErr error
	go func() {
		start := time.Now()
		names, err := d.linkNames()
		if err != nil {
			linkErr = err
			links <- result{}
			return
		}
		liveNames, liveErr := liveSessionNames(d.e.home)
		res := result{names: map[string]string{}, linkIDs: sourceLinkIDs(sources, names, d.e.home, liveNames),
			searchPaths: names, liveNames: liveNames, liveErr: liveErr, files: len(sources)}
		for path, f := range d.files {
			if f.name != "" {
				res.names[path] = f.name
			}
		}
		d.tracef("link ids", start, len(res.linkIDs))
		links <- res
	}()
	var inDB []stored
	var missing error
	for _, src := range sources {
		f := d.files[src.Path]
		if f == nil {
			missing = fmt.Errorf("transcript %s is not in the database", src.Path)
			break
		}
		inDB = append(inDB, stored{src: src, file: f})
	}
	var all []sortedHit
	var hitsErr error
	var raw rawSummary
	if missing == nil && len(inDB) > 0 {
		all, raw, hitsErr = d.hitsAndRaw(inDB)
	}
	res := <-links
	if linkErr != nil {
		return result{}, linkErr
	}
	if missing != nil {
		return res, missing
	}
	if hitsErr != nil {
		return res, hitsErr
	}
	res.raw = raw
	bad := map[string]badLines{}
	if err := d.badLines(inDB, bad); err != nil {
		return res, err
	}
	for _, src := range sources {
		b := bad[src.Path]
		res.bad += b.n
		if b.first != nil && res.firstBad == nil {
			res.firstBad = fmt.Errorf("%s %w", res.linkIDs[src.Path], b.first)
		}
	}
	start := time.Now()
	sortHits(all)
	d.tracef("sort", start, len(all))
	res.hits = make([]hit, len(all))
	for i := range all {
		res.hits[i] = all[i].hit
	}
	return res, nil
}

// hitsAndRaw are the events of the sources and, under --raw, what it matched beyond them; both take the lines of
// one pass over raw.
func (d *dbPath) hitsAndRaw(inDB []stored) ([]sortedHit, rawSummary, error) {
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
// (rawSummary). The channel is nil when there is nothing to count: no --raw, or --usage, whose report has no such
// note. The cancel func stops the count once the call no longer waits for it.
func (d *dbPath) startRawSummary(inDB []stored) (<-chan rawSummary, context.CancelFunc) {
	if d.opts.raw == "" || d.opts.usage {
		return nil, func() {}
	}
	// a slow count drops only the note, so it gives up well before the call does: at half of the time left
	left := dbQueryTimeout
	if deadline, ok := d.ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	ctx, cancel := context.WithTimeout(d.ctx, left/2)
	done := make(chan rawSummary, 1)
	go func() { done <- d.rawSummary(ctx, inDB) }()
	return done, cancel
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
	filter, err := eventFilter(d.opts, params)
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
	if d.e.backend == backendDBOnly {
		lines := d.snapshotLineParams(ids, false)
		params["file_lines"] = chUints(lines)
		sql += " AND line <= transform(file_id, {files:Array(UInt64)}, {file_lines:Array(UInt64)}, toUInt64(0))"
	}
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
	fileID  uint64
	matched bool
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
	if d.opts.usage {
		hits, err = d.usageHits(ids, kinds, byID)
	} else {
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

type eventTextStart struct{ at, flat int }

func (d *dbPath) eventRows(ids []uint64, kinds []string, byID map[uint64]stored) ([]sortedHit, error) {
	width := d.opts.width
	var grep string
	if d.opts.context > 0 {
		_, params, err := grepCondition(d.opts.grep)
		if err != nil {
			return nil, fmt.Errorf("context grep: %w", err)
		}
		grep = params["grep"]
	}
	selectRows := d.selectEvents
	if d.opts.context > 0 {
		var err error
		ids, err = d.contextMatchIDs(ids, kinds)
		if err != nil {
			return nil, err
		}
		selectRows = d.selectContextEvents
	}
	rows, err := selectRows("events", d.eventQuery(width, grep), ids, kinds)
	if err != nil {
		return nil, err
	}
	hits, starts, err := d.parseEventRows(rows, byID)
	if err != nil {
		return nil, err
	}
	if d.opts.context > 0 {
		indexes := contextIndexes(hits, d.opts.context)
		selected := make([]bool, len(hits))
		for _, idx := range indexes {
			selected[idx] = true
		}
		filtered := make([]sortedHit, 0, len(indexes))
		remap := make([]int, len(hits))
		for i := range remap {
			remap[i] = -1
		}
		for i := range hits {
			if selected[i] {
				remap[i] = len(filtered)
				filtered = append(filtered, hits[i])
			}
		}
		filteredStarts := make([]eventTextStart, 0, len(starts))
		for _, start := range starts {
			if remap[start.at] >= 0 {
				filteredStarts = append(filteredStarts, eventTextStart{at: remap[start.at], flat: start.flat})
			}
		}
		hits, starts = filtered, filteredStarts
	}
	if err := d.cutEventTexts(hits, starts, width); err != nil {
		return nil, err
	}
	return hits, nil
}

func (d *dbPath) eventQuery(width int, grep string) func(where) chQuery {
	return func(w where) chQuery {
		projection, matchExpr := "text, 0", ""
		if width > 0 {
			projection = eventTextSQL
			w.params["cut"] = strconv.Itoa(textCut(width))
			w.params["whole"] = strconv.Itoa(max(wholeText, textCut(width)))
			w.params["ws"] = chString(spaceClass + "+")
			w.params["trim"] = chString("^" + spaceClass + "+|" + spaceClass + "+$")
		}
		if d.opts.context > 0 {
			// Match full event text on the server while returning only the normal listing projection.
			w.params["grep"] = grep
			matchExpr = ", match(concat(who, ' ', text), {grep:String})"
		}
		return chQuery{SQL: "SELECT file_id, line, seq, toUnixTimestamp64Milli(ts), role, who, subtype, " + projection + ", _part, _part_offset" + matchExpr + " FROM events WHERE " + w.sql,
			Params: w.params, Settings: w.settings, Table: w.table}
	}
}

func (d *dbPath) contextMatchIDs(ids []uint64, kinds []string) ([]uint64, error) {
	w, err := d.whereOptions(d.opts, ids, kinds)
	if err != nil {
		return nil, err
	}
	rows, err := d.query(chQuery{Name: "context-matches", SQL: "SELECT DISTINCT file_id FROM events WHERE " + w.sql,
		Params: w.params, Settings: w.settings, Table: w.table})
	if err != nil {
		return nil, err
	}
	matched := make(map[uint64]struct{}, len(rows))
	for _, row := range rows {
		if len(row) == 0 {
			return nil, errors.New("context-matches: missing file_id")
		}
		id, err := strconv.ParseUint(row[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("context-matches file_id %q: %w", row[0], err)
		}
		matched[id] = struct{}{}
	}
	ids = make([]uint64, 0, len(matched))
	for id := range matched {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func (d *dbPath) parseEventRows(rows [][]string, byID map[uint64]stored) ([]sortedHit, []eventTextStart, error) {
	hits := make([]sortedHit, 0, len(rows))
	var starts []eventTextStart
	wantFields := 11
	if d.opts.context > 0 {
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
		if !ok || line > s.file.evLines {
			// a row past ev_lines of the files row is not confirmed: a load still running or stopped before its
			// files row writes it; the listing ends where the files row says, and nothing is read from disk
			continue
		}
		h := sortedHit{hit: hit{src: s.src, ev: dbEvent(line, ms, row[4], row[5], row[7])}, seq: seq, rank: roleRank[transcript.Role(row[4])], part: row[9],
			off: off, fileID: id}
		h.ev.Subtype = row[6]
		if d.opts.context > 0 {
			h.matched = row[11] == "1"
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

func contextIndexes(all []sortedHit, n int) []int {
	byFile := make(map[string][]int)
	for i := range all {
		byFile[all[i].src.Path] = append(byFile[all[i].src.Path], i)
	}
	keep := make([]bool, len(all))
	for _, indexes := range byFile {
		slices.SortFunc(indexes, func(i, j int) int {
			return cmp.Or(cmp.Compare(all[i].hit.ev.Line, all[j].hit.ev.Line), cmp.Compare(all[i].seq, all[j].seq))
		})
		matches := make([]bool, len(indexes))
		for pos, idx := range indexes {
			matches[pos] = all[idx].matched
		}
		window := contextWindow(matches, n)
		for pos, yes := range window {
			if yes {
				keep[indexes[pos]] = true
			}
		}
	}
	var out []int
	for i := range all {
		if keep[i] {
			out = append(out, i)
		}
	}
	return out
}

// wholeTexts reads the whole text of the events at idx: masking shrank their start below the cut.
func (d *dbPath) wholeTexts(hits []sortedHit, idx []int) error {
	type rowKey struct {
		file uint64
		line int
		role transcript.Role
		part string
		off  uint64
	}
	var pairs strings.Builder
	pairs.WriteByte('[')
	ids := map[uint64]bool{}
	for i, j := range idx {
		if i > 0 {
			pairs.WriteByte(',')
		}
		fmt.Fprintf(&pairs, "(%d,%d)", hits[j].fileID, hits[j].ev.Line)
		ids[hits[j].fileID] = true
	}
	pairs.WriteByte(']')
	idList := make([]uint64, 0, len(ids))
	for id := range ids {
		idList = append(idList, id)
	}
	rows, err := d.query(chQuery{Name: "texts", SQL: "SELECT file_id, line, role, _part, _part_offset, text FROM events WHERE file_id IN {files:Array(UInt64)} " +
		"AND (file_id, line) IN {pairs:Array(Tuple(UInt64, UInt32))}", Params: map[string]string{"files": chUints(idList), "pairs": pairs.String()}})
	if err != nil {
		return err
	}
	texts := map[rowKey]string{}
	for _, row := range rows {
		if len(row) != 6 {
			return fmt.Errorf("texts: %d fields in a row, want 6", len(row))
		}
		p := fields{row: row}
		k := rowKey{file: p.uint(0), line: p.int(1), role: transcript.Role(row[2]), part: row[3], off: p.uint(4)}
		if p.err != nil {
			return fmt.Errorf("texts: %w", p.err)
		}
		texts[k] = row[5]
	}
	for _, j := range idx {
		h := &hits[j]
		text, ok := texts[rowKey{file: h.fileID, line: h.ev.Line, role: h.ev.Role, part: h.part, off: h.off}]
		if !ok {
			// merged between the two reads: the rows of the line moved
			return fmt.Errorf("texts: the event %s:%d is gone between two reads", h.src.ID, h.ev.Line)
		}
		h.ev.Text, h.cut = text, nil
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

// A group keeps its selected source for both batch and individual reads.
type refGroup struct {
	src    source
	err    error
	lines  []int
	events map[int][]transcript.Event
	tail   *dbOnlyTailRead
}

func (d *dbPath) resolveRefs(refs []eventRef) map[string]*refGroup {
	groups := make(map[string]*refGroup)
	resolved := true
	for _, ref := range refs {
		g := groups[ref.id]
		if g == nil {
			src, err := d.resolveSource(ref.id, ref.line)
			g = &refGroup{src: src, err: err}
			groups[ref.id] = g
			if err != nil {
				resolved = false
			}
		}
		g.lines = append(g.lines, ref.line)
	}
	// A missing or ambiguous name anywhere in the request rules out disk reads,
	// including a tail belonging to an earlier group.
	for id, g := range groups {
		if g.err == nil {
			d.prepareGroup(id, g, resolved)
		}
	}
	return groups
}

func (d *dbPath) prepareGroup(id string, g *refGroup, allowTail bool) {
	file := d.files[g.src.Path]
	if file == nil || file.id == 0 || transcriptdb.IsCodexKind(file.kind) {
		return
	}
	limit := file.lines
	if d.e.backend == backendDBOnly {
		limit = min(limit, file.evLines)
		if allowTail && d.lookup.IsLiveClaudeFile(id, file.path) {
			wanted := make(map[int]bool)
			for _, line := range g.lines {
				if line > file.evLines {
					wanted[line] = true
				}
			}
			if len(wanted) > 0 {
				g.tail = readDBOnlyTail(file, wanted)
			}
		}
	}
	if len(g.lines) < 2 || slices.ContainsFunc(g.lines, func(line int) bool { return line > limit }) {
		return
	}
	// Retry a failed batch one line at a time, retaining the original selection.
	if events, err := transcript.EventsAtLinesFromDB(d.ctx, d.c, file.id, g.lines); err == nil {
		g.events = events
	}
}

// refs writes in argument order, preserving successful lines next to bad names.
// An unavailable database line still refuses the whole db-only answer.
func (d *dbPath) refs(refs []eventRef, stdout, stderr io.Writer) (int, error) {
	width := 0
	if d.opts.widthSet {
		width = d.opts.width
	}
	groups := d.resolveRefs(refs)
	var out, errs bytes.Buffer
	var firstErr error
	code := 0
	for _, ref := range refs {
		result, err := d.showRef(ref, groups[ref.id], width, &out, &errs)
		if err != nil {
			addDBOnlyRefusal(d.e, err.Error())
			if firstErr == nil {
				firstErr = err
			}
		}
		code = max(code, result)
	}
	if firstErr != nil {
		return 0, firstErr
	}
	if _, err := io.Copy(stdout, &out); err != nil {
		return 0, fmt.Errorf("write output: %w", err)
	}
	if _, err := io.Copy(stderr, &errs); err != nil {
		return 0, fmt.Errorf("write output: %w", err)
	}
	return code, nil
}

func canReadRefFiles(err error) bool {
	return errors.Is(err, transcript.ErrEventQuery) || errors.Is(err, errLiveSessionNotLoaded) || errors.Is(err, transcript.ErrTranscriptIDNotInDatabase)
}

func (d *dbPath) refEvents(ref eventRef, g *refGroup) ([]transcript.Event, error) {
	if g.err != nil {
		return nil, g.err
	}
	if tail := g.tail; tail != nil && ref.line > tail.file.evLines {
		if tail.err != nil {
			return nil, fmt.Errorf("live tail: %w", tail.err)
		}
		if ref.line > tail.lastLine {
			return nil, fmt.Errorf("live tail: no line %d in transcript (last line %d)", ref.line, tail.lastLine)
		}
		addDBOnlyTail(d.e, dbOnlyTail{id: ref.id, path: tail.file.path, evLines: tail.file.evLines, lines: []int{ref.line}})
		return tail.events[ref.line], nil
	}
	if err := d.checkDBOnlyFile(d.files[g.src.Path], g.src.ID); err != nil {
		return nil, err
	}
	if g.events != nil {
		return g.events[ref.line], nil
	}
	return d.lookup.EventsAt(d.ctx, d.c, g.src, ref.line)
}

func (d *dbPath) showRef(ref eventRef, g *refGroup, width int, w, stderr io.Writer) (int, error) {
	src := g.src
	events, err := d.refEvents(ref, g)
	if err != nil && d.e.backend != backendDBOnly && canReadRefFiles(err) {
		reason := err
		if src.Path != "" {
			events, err = transcript.EventsOnDisk(src, ref.line)
		} else {
			src, err = transcript.NewEventResolver(transcript.EventRootsForHome(d.e.home)).Resolve(ref.id)
			if err == nil {
				events, err = transcript.EventsOnDisk(src, ref.line)
			}
		}
		if err == nil {
			fmt.Fprintf(stderr, "tl: reading files instead: %v\n", reason)
		} else if errors.Is(err, transcript.ErrNoLiveSessionOrTranscript) {
			// The files confirm the miss. Keep the database diagnostic.
			err = reason
		}
	}
	if err != nil {
		if d.e.backend == backendDBOnly {
			if g.err == nil {
				return 0, fmt.Errorf("REF %s:%d: %w", ref.id, ref.line, err)
			}
			addDBOnlyRefusal(d.e, err.Error())
		} else {
			err = refError(ref, src, d.e.home, err)
		}
		fmt.Fprintf(stderr, "tl: %v\n", err)
		return failureCode(err), nil
	}
	return writeRef(ref, src, events, width, d.e, w), nil
}

func readDBOnlyTail(file *dbFile, wanted map[int]bool) *dbOnlyTailRead {
	read := &dbOnlyTailRead{file: file, events: make(map[int][]transcript.Event)}
	if _, err := os.Stat(file.path); err != nil {
		read.err = fmt.Errorf("stat transcript: %w", err)
		return read
	}
	f, err := os.Open(file.path)
	if err != nil {
		read.err = fmt.Errorf("open transcript: %w", err)
		return read
	}
	counted := &physicalLineReader{r: f}
	_, read.err = transcript.ReadReader(file.path, counted, nil, func(ev transcript.Event) {
		if wanted[ev.Line] {
			read.events[ev.Line] = append(read.events[ev.Line], ev)
		}
	})
	read.lastLine = counted.lines()
	if closeErr := f.Close(); read.err == nil && closeErr != nil {
		read.err = closeErr
	}
	return read
}

// printRef prints the events of one line in full, the way showRef does.
func printRef(ref string, lineNo, width int, found []sortedHit, w io.Writer) int {
	ref = strings.TrimPrefix(ref, idPrefix)
	if len(found) == 0 {
		fmt.Fprintf(w, "tl: no event at %s:%d (service record, unparsable line or out of range)\n", ref, lineNo)
		return exitNone
	}
	for i := range found {
		ev := &found[i].ev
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
