package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// config — what the loader is told by its flags.
type config struct {
	home, db, state string
	cpuProfile      string
	once            bool
	tick, idle      time.Duration // pass period; a file that has not grown this long releases its parser
	rescan, sweep   time.Duration // full listing period; every known file and folder is looked at once per sweep
	batch           int           // raw bytes per insert
	inotify         bool
	lock            string        // folder of the lock files; "" — no lock (tests)
	logEvery        time.Duration // least time between two reconciles of usage_log (usagelog.go)
	cutImages       time.Duration // images of transcripts not written to for so long are cut (images.go); 0 — kept
	held            string        // folder with copies of transcripts that may come back
}

// loader keeps the files in the tables in step with the files on disk.
type loader struct {
	cfg   config
	srv   *server
	stop  <-chan struct{}
	log   io.Writer
	logMu sync.Mutex // the merge of files logs beside the passes
	now   func() time.Time
	files map[string]*file // by path
	all   []*file          // every file known, gone ones too: ids, renames, the sweep
	// parsers — the files that got a parser; one that has let it go stays until the next pass looks
	parsers       map[*file]bool
	ids           map[uint64]bool
	dirs          *dirs
	lockFile      *os.File // the lock of the database, held for the life of the process
	st            *status
	batch         batch
	blobs         blobs             // files stored whole (blobs.go)
	unread        map[string]string // by path: the error the last look at the file ended with
	metaUnread    map[string]string // by path of a loaded subagent: why its sidecar does not read
	readErr       error             // of the file visit looks at now
	buf           []byte            // of pieces, shared by the files of one pass; let go after it
	ver           uint64
	sweep         int
	run           string // id of this run in the query_id of its writes
	seq           int
	readSource    func(string) (transcript.Source, error)
	needsFullList bool              // a full listing failed, so later incremental passes cannot advance db_through
	adopt         []*file           // files with wait_calls rows of another generation, to compare with raw (adopt.go)
	adopted       []*file           // files compared, whose rows of other generations go once the queue is empty
	fill          []*file           // files with lines event_lines lacks (lines.go)
	fillParts     [][]*file         // of portions that failed, each to go on its own, the last first
	fillHeld      []*file           // files that failed alone and wait
	fillAfter     time.Time         // no fill before it: a portion failed
	pieces        pieceBuild        // of the index piece of event_lines (pieces.go)
	adoptHook     func(stmt string) // tests: called before each copy and delete of adopt.go
	logAt         time.Time         // when usage_log was last reconciled
	// errText is the last error of a retried call; it is cleared when a call succeeds
	errText string
	backoff time.Duration // first wait of a retry
	// totals of this run, for the --once summary
	rawRows, evRows int
	rawBytes        int64
	firstInsert     time.Duration
	firstInsertFeed time.Duration
	firstLoad       time.Duration
	feeding         int
	firstVisit      time.Duration
	firstStat       time.Duration
	firstLookup     time.Duration
	firstSourceRead time.Duration
	firstDescribe   time.Duration
	firstTail       time.Duration
	firstFlushCheck time.Duration
	firstSettle     time.Duration
	firstSchema     time.Duration
	firstKnown      time.Duration
	firstAdoptScan  time.Duration
	firstList       time.Duration
	firstCWDTime    time.Duration
	firstCWD        map[string]cwdResult
}

type cwdResult struct {
	cwd string
	err error
}

func newLoader(cfg config, srv *server, stop <-chan struct{}, log io.Writer, st *status) *loader {
	l := &loader{cfg: cfg, srv: srv, stop: stop, log: log, now: time.Now, files: map[string]*file{}, parsers: map[*file]bool{}, ids: map[uint64]bool{}, st: st, unread: map[string]string{}, metaUnread: map[string]string{}, blobs: newBlobs(),
		backoff: time.Second, readSource: transcript.SourceAt}
	l.dirs = newDirs(cfg.home, l.logf)
	l.run = fmt.Sprintf("%x", time.Now().UnixNano())
	return l
}

// queryPrefix — the start of the query_id of every write of the loaders of this database; a run adds its own id.
func (l *loader) queryPrefix() string { return "tlfeed-" + l.cfg.db + "-" }

// queryID — a new query_id of a write of this run.
func (l *loader) queryID() string {
	l.seq++
	return fmt.Sprintf("%s%s-%d", l.queryPrefix(), l.run, l.seq)
}

// write runs a statement that changes tables (a DELETE, an INSERT ... SELECT) under a query_id of this run.
func (l *loader) write(what, q string, settings url.Values) error {
	return l.retry(what, func() error {
		s := url.Values{"query_id": {l.queryID()}}
		maps.Copy(s, settings)
		return l.srv.post(context.Background(), q, nil, s, nil, 10*time.Minute)
	})
}

// genIs — the condition that the file's latest files row still has the generation f.gen. A write of a stopped
// loader that the server runs late, after the next start moved the file to a new generation, changes nothing.
func (l *loader) genIs(files ...*file) string {
	var b strings.Builder
	for i, f := range files {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "(%d,%d)", f.id, f.gen)
	}
	return fmt.Sprintf("file_id IN (SELECT file_id FROM %s.files FINAL WHERE (file_id, gen) IN (%s))", l.cfg.db, b.String())
}

// killOthers stops the writes of other runs still on the server (a loader killed in the middle of a request) and
// waits for them to end: after it, nothing of theirs comes into the tables but what genIs turns away.
func (l *loader) killOthers() error {
	p := l.queryPrefix()
	q := fmt.Sprintf("KILL QUERY WHERE startsWith(query_id, '%s') AND NOT startsWith(query_id, '%s%s-') SYNC", p, p, l.run)
	return l.exec("stop the writes of a stopped loader", q)
}

func (l *loader) logf(format string, args ...any) {
	l.logMu.Lock()
	defer l.logMu.Unlock()
	fmt.Fprintf(l.log, "tlfeed: "+format+"\n", args...)
}

// retry runs fn until it succeeds or the loader is stopped: a server that is down is waited for, not given up on.
func (l *loader) retry(what string, fn func() error) error {
	wait := l.backoff
	for {
		err := fn()
		if err == nil {
			if l.errText != "" {
				l.logf("%s: ok again", what)
				l.errText = ""
				l.st.setError("")
			}
			return nil
		}
		text := fmt.Sprintf("%s: %v", what, err)
		if text != l.errText {
			l.logf("%s (retrying)", text)
		}
		l.errText = text
		l.st.setError(text)
		l.report() // the state file shows the lag growing while the server is away
		select {
		case <-l.stop:
			return errStopped
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
}

func (l *loader) exec(what, q string) error {
	return l.retry(what, func() error {
		_, err := l.srv.query(context.Background(), q, 10*time.Minute)
		return err
	})
}

// ensureSchema creates the tables if they are not there.
func (l *loader) ensureSchema() error {
	for _, q := range statements(l.cfg.db) {
		if err := l.exec("create tables", q); err != nil {
			return err
		}
	}
	return nil
}

// loadKnown reads the state of every file from the files table. A file whose latest row is dirty was being sent
// when the loader stopped: rows past its stored lines may be in raw, events, event_lines and wait_calls, in part; they
// are deleted and loaded again.
func (l *loader) loadKnown() error {
	var rows [][]string
	if err := l.retry("read files", func() error {
		var err error
		rows, err = l.srv.selectTSV(context.Background(), "SELECT "+fileColumns+" FROM "+l.cfg.db+".files FINAL ORDER BY ver", 10*time.Minute, nil)
		return err
	}); err != nil {
		return err
	}
	covered, err := l.loadWaitCoverage()
	if err != nil {
		return err
	}
	var dirty []*file
	var metadata []*file
	var metadataPath string
	var metadataErr error
	metadataCount := 0
	texts := map[string]string{}
	for _, r := range rows {
		ownTexts(r, texts)
		f, ver, d, err := parseFileRow(l.cfg.home, r)
		if err != nil {
			return err
		}
		if f.metadataErr != nil {
			metadataCount++
			if metadataErr == nil {
				metadataPath, metadataErr = f.src.Path, f.metadataErr
			}
		}
		l.ver = max(l.ver, ver)
		// the stored size can run past the loaded lines: a loader stopped after a files row took the new size
		// and before the lines came; the first look reads the file past ingested
		f.complete = f.size
		f.waitFull = waitCoverageMatches(covered, f)
		if l.restoreMetadata(f, r) {
			metadata = append(metadata, f)
		}
		// a transcript deleted and another one made at its path: the row written last is followed there, and checkTail
		// takes the other one when its bytes are at the path
		l.vanished(f.src.Path)
		l.add(f)
		if d {
			dirty = append(dirty, f)
		}
	}
	if metadataCount > 0 {
		l.logf("restore codex cwd: %d transcript(s) unavailable; first %s: %v", metadataCount, metadataPath, metadataErr)
	}
	if len(dirty) > 0 {
		// the new generation first, then no write of the stopped loader is running, then its rows go
		was := make([]uint64, len(dirty))
		for i, f := range dirty {
			was[i], f.gen = f.gen, l.nextGen()
			f.waitFull = false
			f.reloaded()
		}
		if err := l.storeFiles(dirty, true, was); err != nil {
			return err
		}
	}
	// with or without dirty files: a reconcile of usage_log of a stopped loader may still run on the server, and one
	// of this run must neither run beside it nor get a smaller seq
	if err := l.killOthers(); err != nil {
		return err
	}
	if err := l.readLogSeq(); err != nil {
		return err
	}
	for _, f := range dirty {
		if err := l.purge(f, fmt.Sprintf("stopped while sending lines past %d", f.lines), false); err != nil {
			return err
		}
	}
	if len(metadata) > 0 {
		gens := make([]uint64, len(metadata))
		for i, f := range metadata {
			gens[i] = f.gen
		}
		if err := l.storeFilesKeepSize(metadata, gens); err != nil {
			return err
		}
	}
	return nil
}

func (l *loader) loadWaitCoverage() (map[string][3]string, error) {
	var rows [][]string
	if err := l.retry("read wait coverage", func() error {
		var err error
		rows, err = l.srv.selectTSV(context.Background(), "SELECT file_id, gen, lines, parser_ver FROM "+l.cfg.db+".wait_complete_files FINAL", 10*time.Minute, nil)
		return err
	}); err != nil {
		return nil, err
	}
	covered := make(map[string][3]string, len(rows))
	for _, row := range rows {
		if len(row) == 4 {
			covered[row[0]] = [3]string{row[1], row[2], row[3]}
		}
	}
	return covered, nil
}

func waitCoverageMatches(covered map[string][3]string, f *file) bool {
	mark, ok := covered[strconv.FormatUint(f.id, 10)]
	return ok && mark[0] == strconv.FormatUint(f.gen, 10) && mark[1] == strconv.Itoa(f.lines) && mark[2] == strconv.Itoa(waitrec.Version) && transcriptdb.IsCodexKind(f.kind)
}

// restoreMetadata fills what a files row loaded before a column lacks and the file still gives: the description and
// the agent of a subagent, the cwd and the account of a rollout. True — the row is to be written again.
func (l *loader) restoreMetadata(f *file, row []string) bool {
	changed := false
	sub := strings.Contains(f.src.Path, string(filepath.Separator)+"subagents"+string(filepath.Separator))
	if sub && (f.src.Description == "" || f.src.Agent.Type == "") {
		l.rememberSubMeta(f)
		src, err := l.readSource(f.src.Path)
		if err != nil {
			l.subMetaFailed(f, err) // refreshSubMeta reads it again
		}
		changed = err == nil && f.takeSubMeta(src)
	}
	if sub && row[fileCol["agent_id"]] == "" && transcript.SubAgentID(f.src.Path) != "" {
		changed = true
	}
	if f.cwd != "" && row[fileCol["cwd"]] == "" {
		changed = true
	}
	if transcriptdb.IsCodexKind(f.kind) && f.account == "" {
		if account, err := transcript.CodexAccount(f.src.Path); err == nil && account != "" {
			f.account, changed = account, true
		}
	}
	return changed
}

// takeSubMeta takes the description and the agent the sidecar gives, the agent as a whole, and tells whether they
// are new. What the sidecar lacks (it is being written, or is no JSON) stays as it was.
func (f *file) takeSubMeta(src transcript.Source) bool {
	was, agentWas := f.src.Description, f.src.Agent
	if src.Description != "" {
		f.src.Description = src.Description
	}
	if src.Agent != (transcript.AgentMeta{}) {
		f.src.Agent = src.Agent
	}
	return f.src.Description != was || f.src.Agent != agentWas
}

// subMetaFailed names a subagent whose sidecar does not read; the sidecar is read again every pass.
func (l *loader) subMetaFailed(f *file, err error) {
	if !f.metaFailed {
		l.logf("subagent metadata: %v", err)
	}
	f.metaFailed = true
	l.metaUnread[f.src.Path] = reason(f.src.Path, err)
}

// rememberSubMeta stores the sidecar's current identity, including its absence, so unchanged metadata is not read again.
func (l *loader) rememberSubMeta(f *file) {
	l.rememberSubMetaPath(f, f.src.Path)
}

func (l *loader) rememberSubMetaPath(f *file, transcriptPath string) {
	path := strings.TrimSuffix(transcriptPath, ".jsonl") + ".meta.json"
	st, err := os.Stat(path)
	f.metaSeen = true
	f.metaExists = err == nil
	f.metaSize, f.metaMTime, f.metaInode = 0, time.Time{}, 0
	if err == nil {
		f.metaSize, f.metaMTime, f.metaInode = st.Size(), st.ModTime(), transcript.Inode(st)
	}
}

// refreshSubMeta picks up a sidecar that appeared, changed or became readable after the transcript was first read.
func (l *loader) refreshSubMeta(f *file) (bool, error) {
	if f.kind != "sub" || f.src.Description != "" && !f.metaFailed {
		return false, nil
	}
	path := strings.TrimSuffix(f.src.Path, ".jsonl") + ".meta.json"
	st, err := os.Stat(path)
	if err != nil && !transcript.Absent(err) {
		l.dirs.failed(path, err) // a folder above it is at fault
		return false, err
	}
	exists := err == nil
	if !f.metaFailed && !exists && f.metaSeen && !f.metaExists {
		return false, nil
	}
	if !f.metaFailed && exists && f.metaSeen && f.metaExists && f.metaSize == st.Size() && f.metaMTime.Equal(st.ModTime()) && f.metaInode == transcript.Inode(st) {
		return false, nil
	}
	src, readErr := l.readSource(f.src.Path)
	if readErr != nil {
		return false, readErr
	}
	f.metaFailed = false
	taken := f.takeSubMeta(src)
	// Cache the state observed before reading; a concurrent sidecar change will be noticed next pass.
	f.metaSeen, f.metaExists = true, exists
	f.metaSize, f.metaMTime, f.metaInode = 0, time.Time{}, 0
	if exists {
		f.metaSize, f.metaMTime, f.metaInode = st.Size(), st.ModTime(), transcript.Inode(st)
	}
	return taken, nil
}

func (l *loader) add(f *file) {
	l.all = append(l.all, f)
	if f.id != 0 {
		l.ids[f.id] = true
	}
	if !f.gone {
		l.files[f.src.Path] = f
		l.dirs.addFileDir(f.src.Path, f.mtime)
	}
}

// listAll — every transcript tl --all --codex --codex-ext reads, with their folders; the files stored whole are
// queued.
func (l *loader) listAll() ([]string, error) {
	var paths []string
	for _, pattern := range transcript.SourcePatterns(l.cfg.home, true, true) {
		found, unread, err := transcript.ExpandPattern(pattern)
		l.noteUnreadFolders(unread)
		if err != nil {
			return nil, err
		}
		paths = append(paths, found...)
	}
	for _, root := range l.dirs.codexRoots {
		found, unread, err := transcript.ExpandPattern(transcript.CodexRolloutPattern(root))
		l.noteUnreadFolders(unread)
		if err != nil {
			return nil, err
		}
		paths = append(paths, found...)
	}
	if err := l.listBlobs(); err != nil {
		return nil, err
	}
	slices.Sort(paths)
	for _, path := range paths {
		l.dirs.addFileDir(path, time.Time{}) // what does not read of a file is told by its visit
	}
	return paths, nil
}

func (l *loader) noteUnreadFolders(unread map[string]error) {
	for folder, err := range unread {
		l.dirs.failed(folder, err)
	}
}

// preloadCWD reads Codex metadata concurrently before the serial visit pass.
func (l *loader) preloadCWD(paths []string) {
	l.firstCWD = make(map[string]cwdResult)
	type job struct{ path string }
	jobs := make(chan job)
	results := make(chan struct {
		path string
		cwdResult
	})
	workers := min(max(runtime.GOMAXPROCS(0), 1), 8)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for j := range jobs {
				cwd, err := transcript.CodexProjectCWD(j.path)
				results <- struct {
					path string
					cwdResult
				}{j.path, cwdResult{cwd: cwd, err: err}}
			}
		})
	}
	go func() {
		for _, path := range paths {
			if l.files[path] != nil {
				continue
			}
			kind, _ := kindOf(l.cfg.home, transcript.Source{Path: path})
			if transcriptdb.IsCodexKind(kind) {
				jobs <- job{path: path}
			}
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()
	for result := range results {
		l.firstCWD[result.path] = result.cwdResult
	}
}

func (l *loader) describe(f *file, src transcript.Source) error {
	// A prefetched answer serves one describe; a failed prefetch is read again, the file may have grown its header since.
	if result, ok := l.firstCWD[src.Path]; ok {
		delete(l.firstCWD, src.Path)
		if result.err == nil {
			return f.describeWithCWD(l.cfg.home, src, result.cwd, nil)
		}
	}
	return f.describe(l.cfg.home, src)
}

// visit looks at one path, loads what is new in it and records whether the file reads.
func (l *loader) visit(path string) error {
	l.readErr = nil
	if err := l.visitPath(path); err != nil {
		return err
	}
	if f := l.files[path]; f != nil {
		f.stale = f.stale || l.readErr != nil
		if f.id != 0 && f.stale != f.ack.stale {
			l.batch.touch(f)
		}
	}
	if l.readErr == nil {
		delete(l.unread, path)
		return nil
	}
	l.unread[path] = reason(path, l.readErr)
	return nil
}

func (l *loader) visitPath(path string) error {
	started := time.Now()
	st, err := os.Stat(path)
	l.firstStat += time.Since(started)
	if err != nil {
		l.fileErr(path, err)
		l.dirs.failed(path, err)
		l.vanished(path)
		return nil
	}
	if !st.Mode().IsRegular() {
		l.vanished(path)
		return nil
	}
	started = time.Now()
	f, err := l.lookup(path, st)
	l.firstLookup += time.Since(started)
	if err != nil {
		l.fileErr(path, err)
		return nil
	}
	if st.Size() == f.size && st.ModTime().UnixMilli() == f.mtime.UnixMilli() && transcript.Inode(st) == f.inode && f.complete <= f.ingested && f.evLines >= f.lines && !f.stale {
		return nil
	}
	started = time.Now()
	f, err = l.checkTail(f, st)
	l.firstTail += time.Since(started)
	if err != nil {
		return err
	}
	if l.readErr != nil && f.inode != transcript.Inode(st) {
		return nil // another file, maybe: the loaded one may be found by its inode at a new path
	}
	changed := f.inode != transcript.Inode(st) || f.mtime.UnixMilli() != st.ModTime().UnixMilli() || f.size != st.Size()
	f.size, f.mtime, f.inode = st.Size(), st.ModTime(), transcript.Inode(st)
	if changed && l.now().Sub(f.mtime) < recentTask {
		l.dirs.activate(path) // a worker task written to again: its session folders are watched from now
	}
	if changed && f.id != 0 {
		l.batch.touch(f) // the file row records the new size, time and inode
	}
	l.feeding++
	started = time.Now()
	err = l.load(f)
	l.firstLoad += time.Since(started)
	l.feeding--
	return err
}

// fileErr logs and records a transcript that cannot be read; one that is gone is not an error: transcripts come and go.
func (l *loader) fileErr(path string, err error) {
	if !transcript.Absent(err) {
		if l.unread[path] == "" { // it is visited every pass until it reads
			l.logf("%s: %v", path, err)
		}
		l.readErr = err
	}
}

// vanished — the path is no longer a file: its parser goes, the file waits to come back or to be found renamed.
func (l *loader) vanished(path string) {
	if f := l.files[path]; f != nil {
		f.gone, f.follow, f.parsed, f.complete = true, nil, 0, f.ack.ingested
		delete(l.files, path)
	}
}

// lookup — the file followed at path: known there, renamed to it, or new.
func (l *loader) lookup(path string, st os.FileInfo) (*file, error) {
	f := l.files[path]
	if f == nil {
		meta := &file{src: transcript.Source{Path: path}}
		if filepath.Base(filepath.Dir(path)) == "subagents" {
			l.rememberSubMetaPath(meta, path)
		}
		started := time.Now()
		src, err := l.readSource(path)
		l.firstSourceRead += time.Since(started)
		if err != nil {
			return nil, err
		}
		if f, err = l.known(path, transcript.Inode(st), st.Size(), nil); err != nil {
			return nil, err
		}
		if f != nil {
			if err := l.moveTo(f, src); err != nil {
				return nil, err
			}
		} else {
			f = &file{}
			started = time.Now()
			if err := l.describe(f, src); err != nil {
				l.logf("%v", err)
			}
			l.firstDescribe += time.Since(started)
			if f.kind == "sub" {
				f.metaSeen, f.metaExists = meta.metaSeen, meta.metaExists
				f.metaSize, f.metaMTime, f.metaInode = meta.metaSize, meta.metaMTime, meta.metaInode
				if !f.metaSeen && f.src.Description == "" {
					l.rememberSubMeta(f)
				}
			}
			l.add(f)
		}
	}
	if f.gone {
		f.gone = false
		l.files[path] = f
	}
	return f, nil
}

// refreshSubMetadata checks sidecars independently of transcript changes: meta.json may be written later.
func (l *loader) refreshSubMetadata() error {
	var changed []*file
	clear(l.metaUnread)
	for _, f := range l.all {
		if f.gone {
			continue
		}
		taken, err := l.refreshSubMeta(f)
		if err != nil {
			l.subMetaFailed(f, err)
		}
		if taken && f.id != 0 {
			l.batch.touch(f)
			changed = append(changed, f)
			if err := l.flushFull(); err != nil {
				return err
			}
		}
	}
	if len(changed) > 0 {
		return l.flush()
	}
	return nil
}

// checkTail — the file whose loaded bytes are at the path of f. Its inode and bytes are those of f: f. They are of
// another known file, moved over f or there before it: that one. Of none: f was cut or written anew and is loaded again.
func (l *loader) checkTail(f *file, st os.FileInfo) (*file, error) {
	path, ino := f.src.Path, transcript.Inode(st)
	sum, ok, err := tailAt(path, f.ingested)
	same := ok && sum == f.tail
	if same && (f.inode == ino || f.inode == 0) { // no inode: a new file, lookup has just searched
		return f, nil
	}
	own := f
	if !same {
		own = nil
	}
	var there *file
	if err == nil {
		there, err = l.known(path, ino, st.Size(), own)
	}
	if err == nil && there != own {
		var src transcript.Source
		if src, err = l.readSource(path); err == nil {
			return there, l.moveTo(there, src)
		}
	}
	if err != nil {
		l.fileErr(path, err) // gone between stat and read, or a read error: the next pass looks again
		f.stale = true
		return f, nil
	}
	if same {
		return f, nil
	}
	why := "loaded bytes changed"
	if !ok {
		why = fmt.Sprintf("size %d below loaded %d", st.Size(), f.ingested)
	}
	return f, l.rewind(f, why)
}

// known finds a known file that now lives at path: the same inode, its old path gone, and the loaded bytes
// still there. A new file that got the inode of a deleted one does not have those bytes and gets its own id.
// The same goes for a deleted file that comes back at its path (rebuilt from raw): with its loaded bytes it keeps
// its id, without them it is a new file and the old rows stay. best — the file followed at the path, when it has its
// bytes there. Several may have them, a transcript and its copy: the one of this inode is there, then the one with
// more lines loaded.
func (l *loader) known(path string, ino uint64, size int64, best *file) (*file, error) {
	for _, f := range l.all {
		if f.ingested == 0 || size < f.ingested {
			continue
		}
		if f.src.Path == path {
			if !f.gone {
				continue
			}
		} else if f.inode != ino || l.alive(f.src.Path, ino) {
			continue
		}
		if best != nil && (f.inode != ino && best.inode == ino || (f.inode == ino) == (best.inode == ino) && f.ingested <= best.ingested) {
			continue
		}
		sum, ok, err := tailAt(path, f.ingested)
		if err != nil {
			return nil, err
		}
		if ok && sum == f.tail {
			best = f
		}
	}
	return best, nil
}

// moveTo — a known file is at the path of src now; the one followed there is gone.
func (l *loader) moveTo(f *file, src transcript.Source) error {
	path := src.Path
	if f.src.Path == path {
		l.logf("%s: back, id %d kept", path, f.id)
	} else {
		l.logf("%s: renamed from %s, id %d kept", path, f.src.Path, f.id)
	}
	l.vanished(path)
	if l.files[f.src.Path] == f {
		delete(l.files, f.src.Path)
	}
	oldKind := f.kind
	if newKind, _ := kindOf(l.cfg.home, src); newKind != oldKind {
		// Flush the queued rows while their path and kind still match the stored events. If
		// interrupted after this write, the old path will be discovered as renamed next time.
		if err := l.flush(); err != nil {
			return err
		}
	}
	if err := l.describe(f, src); err != nil {
		l.logf("%v", err)
	}
	f.gone, f.complete = false, f.size // vanished took the lines not loaded yet for lost
	l.files[path] = f
	l.dirs.addFileDir(path, f.mtime)
	if f.kind != oldKind {
		return l.reloadEvents(f, "file kind changed")
	}
	l.batch.touch(f)
	return nil
}

// alive: the old path still has the inode — a second link, both paths are files of their own. An old path that
// cannot be stat'ed for another reason than being gone counts as alive: the new path then gets its own id.
func (l *loader) alive(old string, ino uint64) bool {
	st, err := os.Stat(old)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		l.logf("%s: %v", old, err)
		return true
	}
	return transcript.Inode(st) == ino
}

// rewind — the file is shorter than what is loaded, or the loaded bytes changed: its rows go and it is loaded
// again.
func (l *loader) rewind(f *file, why string) error {
	if err := l.flush(); err != nil {
		return err
	}
	f.lines, f.evLines, f.elFrom, f.ingested, f.complete, f.tail, f.cut, f.start = 0, 0, 0, 0, 0, 0, 0, startScan{}
	f.reloaded()
	f.first, f.last, f.bad, f.badBase, f.name, f.follow, f.parsed = time.Time{}, time.Time{}, 0, 0, "", nil, 0
	return l.truncate(f, "rewind ("+why+")", true)
}

// reloadEvents — a rollout began to write message events, so the events of its earlier lines change (see
// transcript.ErrFollowRestart): they are deleted and parsed again from the first line; raw stays.
func (l *loader) reloadEvents(f *file, why string) error {
	if err := l.flush(); err != nil {
		return err
	}
	f.evLines, f.elFrom, f.follow, f.parsed, f.first, f.last, f.badBase = 0, 0, nil, 0, time.Time{}, time.Time{}, 0
	f.reloaded()
	return l.truncate(f, why, false)
}

// truncate makes the tables hold the file up to its lines (raw) and evLines (events) and no more. The rows past
// them are deleted under a dirty files row of a new generation: the tokens of the next inserts differ from those
// of the deleted rows, which the server still remembers, and a loader stopped in the middle does it again at its
// next start.
func (l *loader) truncate(f *file, why string, clearUsage bool) error {
	if err := l.flush(); err != nil {
		return err
	}
	f.waitFull = false
	was := f.gen
	f.gen = l.nextGen()
	if err := l.storeFiles([]*file{f}, true, []uint64{was}); err != nil {
		return err
	}
	return l.purge(f, why, clearUsage)
}

// purge deletes the rows of a file of the new generation past its lines and evLines (event_lines and wait_calls, the
// latter of every version, with the lines of events), then stores it clean. The wait_calls rows it keeps stay of the old
// generation, which a reader does not take, until the next start compares them with raw (adopt.go). usage
// has rows merged over the parts of a reply, so rows inside 89 days are made again from events; older rows stay when
// the transcript is unchanged because their events may have been removed by TTL. A raw-file rewind clears all usage
// because replies removed from the transcript can no longer be matched after TTL removes their events. Every statement
// holds only while the file keeps this generation.
func (l *loader) purge(f *file, why string, clearUsage bool) error {
	l.logf("%s: %s: rows of id %d past line %d (events past %d) deleted", f.src.Path, why, f.id, f.lines, f.evLines)
	db, gen := l.cfg.db, l.genIs(f)
	usageCutoff := l.now().UTC().Truncate(time.Second)
	withinRetention := eventWithinRetentionAt("ts", usageCutoff, eventUsageRebuildDays)
	usageDelete := fmt.Sprintf("DELETE FROM %s.usage WHERE file_id = %d AND %s AND %s", db, f.id, withinRetention, gen)
	if clearUsage {
		usageDelete = fmt.Sprintf("DELETE FROM %s.usage WHERE file_id = %d AND %s", db, f.id, gen)
	}
	l.stopPieces()
	if err := l.write("end the cut of images", stopImageCut(db), nil); err != nil {
		return err
	}
	for _, q := range []string{
		fmt.Sprintf("DELETE FROM %s.events WHERE file_id = %d AND line > %d AND %s", db, f.id, f.evLines, gen),
		fmt.Sprintf("DELETE FROM %s.event_lines WHERE file_id = %d AND line > %d AND %s", db, f.id, f.evLines, gen),
		fmt.Sprintf("DELETE FROM %s.wait_calls WHERE file_id = %d AND line > %d AND %s", db, f.id, f.evLines, gen),
		fmt.Sprintf("DELETE FROM %s.replies WHERE file_id = %d AND line > %d AND %s", db, f.id, f.evLines, gen),
		usageDelete,
		fmt.Sprintf("DELETE FROM %s.raw WHERE file_id = %d AND line > %d AND %s", db, f.id, f.lines, gen),
	} {
		if err := l.write("delete rows past the stored lines", q, nil); err != nil {
			return err
		}
	}
	if f.evLines > 0 {
		q := fmt.Sprintf("INSERT INTO %s.usage (%s) SELECT %s FROM %s.events WHERE file_id = %d AND (reply_id != '' OR request_id != '') AND %s AND %s",
			db, usageColumns, usageSelect, db, f.id, withinRetention, gen)
		settings := url.Values{"insert_deduplication_token": {fmt.Sprintf("usage:%d:g%d", f.id, f.gen)}, "async_insert": {"0"}}
		if err := l.write("usage of the kept events", q, settings); err != nil {
			return err
		}
	}
	// the statements above did nothing if the file has a newer generation; then the clean row is turned away too
	if err := l.storeFiles([]*file{f}, false, []uint64{f.gen}); err != nil {
		return err
	}
	f.commit()
	return nil
}

// storeFiles writes the rows of files now, outside a batch; their size is 0, so a start before the next batch
// looks at them again. was[i] — the generation the stored row of fs[i] must have for its new row to be written.
func (l *loader) storeFiles(fs []*file, dirty bool, was []uint64) error {
	return l.writeFiles(fs, dirty, was, false)
}

// storeFilesKeepSize rewrites metadata on a known row without making the next startup rescan the transcript.
func (l *loader) storeFilesKeepSize(fs []*file, was []uint64) error {
	return l.writeFiles(fs, false, was, true)
}

// filesBatch bounds the files of one statement that lists them: the generation guard of a files insert lists every
// file id in the query, which goes in the request URI, and the server refuses a URI past its limit (a startup rewrites
// thousands of rows); the copy and the delete of adopt.go list them in a query past max_query_size else.
var filesBatch = 500

func (l *loader) writeFiles(fs []*file, dirty bool, was []uint64, keepSize bool) error {
	for len(fs) > filesBatch {
		if err := l.writeFiles(fs[:filesBatch], dirty, was[:filesBatch], keepSize); err != nil {
			return err
		}
		fs, was = fs[filesBatch:], was[filesBatch:]
	}
	var b bytes.Buffer
	ver := l.nextVer()
	var stored []*file
	var gens []uint64
	for i, f := range fs {
		if f.id == 0 {
			continue
		}
		c := *f
		if !keepSize {
			c.size = 0
		}
		fileRow(&b, &c, ver, dirty)
		stored, gens = append(stored, f), append(gens, was[i])
	}
	if len(stored) == 0 {
		return nil
	}
	return l.insert("files", fileColumns, &b, len(stored), fmt.Sprintf("files:v%d", ver), l.filesHeld(stored, gens))
}

// filesHeld — the condition for files rows: the file has no row yet, or its row has the generation gens[i] this
// loader knows. A loader whose file another one has taken on with a new generation writes no row for it.
func (l *loader) filesHeld(fs []*file, gens []uint64) string {
	var ids, pairs strings.Builder
	for i, f := range fs {
		if i > 0 {
			ids.WriteByte(',')
			pairs.WriteByte(',')
		}
		fmt.Fprintf(&ids, "%d", f.id)
		fmt.Fprintf(&pairs, "(%d,%d)", f.id, gens[i])
		if gens[i] != f.gen { // its own row, sent again when the answer was lost
			fmt.Fprintf(&pairs, ",(%d,%d)", f.id, f.gen)
		}
	}
	return fmt.Sprintf("file_id NOT IN (SELECT file_id FROM %s.files FINAL WHERE file_id IN (%s) AND (file_id, gen) NOT IN (%s))",
		l.cfg.db, ids.String(), pairs.String())
}

// gensOf — the generations the loader knows of the files.
func gensOf(fs []*file) []uint64 {
	out := make([]uint64, len(fs))
	for i, f := range fs {
		out[i] = f.gen
	}
	return out
}

// nextGen — a new generation of a file: from the write order, so it is above every earlier one, and two loaders
// that take one at once from the same stored row get different ones (the same only at the same nanosecond); the
// generation filter then lets only the writes of the one whose row is the latest through.
func (l *loader) nextGen() uint64 {
	return l.nextVer()
}

func (l *loader) nextVer() uint64 {
	l.ver = max(l.ver+1, uint64(l.now().UnixNano()))
	return l.ver
}

// load reads the complete lines of the file past what is loaded, parses them and adds their rows to the batch.
func (l *loader) load(f *file) error {
	if f.size <= f.ingested && f.evLines >= f.lines {
		f.complete, f.stale = f.ingested, false // nothing to read, and the loaded end has just been seen in place
		return nil
	}
	f.grown = l.now()
	for {
		err := l.loadOnce(f)
		if !errors.Is(err, transcript.ErrFollowRestart) {
			return err
		}
		if err := l.reloadEvents(f, "message events appeared"); err != nil {
			return err
		}
	}
}

// newParser builds the parser of a file from its start. It learns from all lines it will get which events the file
// writes, and it only keeps the state over the lines whose events are already in the table. A rollout that began
// to write message events after those lines had them made the other way: ErrFollowRestart, its events are made
// again. A file that cannot be read now is left without a parser.
func (l *loader) newParser(f *file) error {
	path := f.src.Path
	if waitrec.IsRollout(path) && f.evLines == 0 {
		f.waitFull = true
	}
	fl := transcript.NewFollow()
	if waitrec.IsRollout(path) {
		if err := fl.OnCodexCommands(func(r transcript.CodexCommandResult) {
			if w, ok := waitrec.Stored(r); ok {
				f.done = append(f.done, w)
			}
		}); err != nil {
			return err
		}
	}
	// the flags as of the end of line evLines, the last whose events are stored
	var before [2]bool
	lines := 0
	if _, err := pieces(path, 0, f.size, min(l.cfg.batch, readPiece), &l.buf, func(p piece) error {
		data := p.data
		if left := f.evLines - lines; left > 0 {
			cut, n := 0, 0
			for n < left && cut < len(data) {
				cut += bytes.IndexByte(data[cut:], '\n') + 1
				n++
			}
			lines += n
			if err := fl.Prescan(data[:cut]); err != nil {
				return err
			}
			before[0], before[1] = fl.MessageEvents()
			data = data[cut:]
		}
		return fl.Prescan(data)
	}); err != nil {
		l.fileErr(path, err)
		f.stale = true
		return nil
	}
	if f.evLines > 0 {
		if user, agent := fl.MessageEvents(); before != [2]bool{user, agent} {
			l.logf("%s: message events began past the stored events", path)
			return transcript.ErrFollowRestart
		}
	}
	if err := fl.SkipThrough(f.evLines); err != nil {
		return err
	}
	f.follow, f.parsed, f.badBase = fl, 0, f.bad
	if f.evLines == 0 {
		f.badBase = 0
	}
	l.parsers[f] = true
	return nil
}

// readPiece — the most of a file read and parsed at once, a longer line apart. The parser starts a file again from its
// first line, and pieces of a whole batch made half a gigabyte of garbage of one long session.
var readPiece = 4 << 20 // tests set it

func (l *loader) loadOnce(f *file) error {
	path, size := f.src.Path, f.size
	if f.follow == nil && f.evLines >= f.lines {
		has, err := transcript.LineEndsAfter(path, f.ingested, size)
		if err != nil {
			l.fileErr(path, err)
			f.stale = true
			return nil
		}
		if !has { // only an incomplete line was added: no parser is built for it
			f.complete, f.stale = f.ingested, false
			return nil
		}
	}
	if f.follow == nil {
		if err := l.newParser(f); err != nil {
			return err
		}
		if f.follow == nil {
			return nil // unreadable now: the next pass tries again
		}
	}
	end, err := pieces(path, f.parsed, size, min(l.cfg.batch, readPiece), &l.buf, func(p piece) error {
		return l.feed(f, p)
	})
	if err != nil {
		if errors.Is(err, transcript.ErrFollowRestart) || errors.Is(err, errStopped) {
			return err
		}
		l.fileErr(path, err)
		f.follow, f.parsed, f.stale = nil, 0, true
		return nil
	}
	f.complete = max(end, f.ingested)
	f.stale = false
	return nil
}

// feed parses one piece of complete lines; raw rows go for lines past f.lines and event
// rows for lines past f.evLines, so a parser that reads the file again from the start sends nothing twice.
func (l *loader) feed(f *file, p piece) error {
	data, end, tail := p.data, p.end, f.tail
	if end > f.ingested {
		var err error
		if tail, err = f.tailWith(p); err != nil {
			return err
		}
	}
	first := f.follow.Lines() + 1
	var evs []transcript.Event
	err := f.follow.Feed(data, func(e transcript.Event) {
		if e.Line > f.evLines {
			evs = append(evs, e)
		}
	})
	if err != nil {
		return err
	}
	f.parsed = end
	f.takeMeta(f.follow.Meta())
	if f.id == 0 {
		// the first event with a time in the lines seen so far; none yet (a file cut before its first event) — mtime
		start := f.mtime
		for i := range evs {
			if !evs[i].Time.IsZero() {
				start = evs[i].Time
				break
			}
		}
		f.id = newID(f.src.Path, start, func(id uint64) bool { return l.ids[id] })
		l.ids[f.id] = true
	}
	b := &l.batch
	b.touch(f)
	line := b.lineRowsOf(f, data, p.at, first, evs, l.now())
	var eventLine int
	var eventSeq uint32
	for i := range evs {
		e := &evs[i]
		if e.Line != eventLine {
			eventLine, eventSeq = e.Line, 0
		}
		b.event(f, e, uint16(min(eventSeq, 65535)))
		if eventSeq < 65535 {
			eventSeq++
		}
		if !e.Time.IsZero() && (f.first.IsZero() || e.Time.Before(f.first)) {
			f.first = e.Time
		}
		if e.Time.After(f.last) {
			f.last = e.Time
		}
	}
	b.results(f)
	if end > f.ingested {
		if p.cut {
			f.cut++
			l.logf("%s: line %d has %d bytes, more than %d: %d stored, without the files inside it", f.src.Path, first, end-p.at, maxLine, len(data))
		}
		f.lines, f.ingested, f.tail = line-1, end, tail
	}
	f.evLines = max(f.evLines, line-1)
	if b.raw.Len()+b.events.Len()+b.lines.Len()+b.waits.Len() >= l.cfg.batch {
		return l.flush()
	}
	return nil
}

// lineRowsOf adds the raw rows of the lines of data past f.lines and the event_lines rows of those with events; data
// starts at byte off with line number line. It gives the number of the line after data.
func (b *batch) lineRowsOf(f *file, data []byte, off int64, line int, evs []transcript.Event, now time.Time) int {
	for ev := 0; len(data) > 0; line++ {
		raw, next, _ := bytes.Cut(data, []byte{'\n'})
		if line > f.lines {
			b.rawPart(f, line)
			f.start.add(line, raw)
			rawRow(&b.raw, f.id, line, off, raw)
			b.rawRows++
			b.rawBytes += int64(len(raw) + 1)
		}
		if ev < len(evs) && evs[ev].Line == line {
			b.line(f, &evs[ev], raw, now)
			for ev < len(evs) && evs[ev].Line == line {
				ev++
			}
		}
		off += int64(len(raw) + 1)
		data = next
	}
	return line
}

// flushFull sends the batch once it names as many files as one insert may.
func (l *loader) flushFull() error {
	if len(l.batch.touched) < maxTouched {
		return nil
	}
	return l.flush()
}

// maxTouched — files in one batch: an insert names each with its generation in the query string, which the server
// takes up to max_query_size (256 KiB by default). A file with no new lines counts too: only its row is written.
var maxTouched = 2000

// batch — the rows of one insert per table, with the files they came from.
type batch struct {
	raw, events, lines, waits           bytes.Buffer
	rawRows, evRows, lineRows, waitRows int
	rawBytes                            int64
	touched                             []*file
	seen                                map[*file]bool
	log                                 []*file // files usage_log takes in this flush (settle), after the events
	rawTok, evTok, lineTok, waitTok     []string
	rawSeen, evSeen, lineSeen, waitSeen map[*file]bool
}

func (b *batch) touch(f *file) {
	if b.seen == nil {
		b.seen, b.rawSeen, b.evSeen, b.lineSeen, b.waitSeen = map[*file]bool{}, map[*file]bool{}, map[*file]bool{}, map[*file]bool{}, map[*file]bool{}
	}
	if !b.seen[f] {
		b.seen[f] = true
		b.touched = append(b.touched, f)
	}
}

// part of the deduplication token: the file and the first line it has in this insert; after a rewind, its
// generation, so the lines loaded again are not taken for a repeat of the deleted ones
func part(f *file, line int) string {
	if f.gen == 0 {
		return fmt.Sprintf("%d:%d", f.id, line)
	}
	return fmt.Sprintf("%d:%d:g%d", f.id, line, f.gen)
}

func (b *batch) rawPart(f *file, line int) {
	if !b.rawSeen[f] {
		b.rawSeen[f] = true
		b.rawTok = append(b.rawTok, part(f, line))
	}
}

func (b *batch) evPart(f *file, line int) {
	if !b.evSeen[f] {
		b.evSeen[f] = true
		b.evTok = append(b.evTok, part(f, line))
	}
}

// event adds the row of an event and, for a command or its output, its wait_calls row.
func (b *batch) event(f *file, e *transcript.Event, seq uint16) {
	b.evPart(f, e.Line)
	eventRow(&b.events, f, e, seq)
	b.evRows++
	if e.Role == transcript.Cmd || e.Role == transcript.Out {
		w := waitrec.FromEvent(*e)
		b.wait(f, &w, seq, string(e.Role))
	}
}

// line adds the event_lines row of a line whose first event is e.
func (b *batch) line(f *file, e *transcript.Event, raw []byte, now time.Time) {
	at, ok := lineTime(e, now)
	if !ok {
		return
	}
	if !b.lineSeen[f] {
		b.lineSeen[f] = true
		b.lineTok = append(b.lineTok, part(f, e.Line))
	}
	lineRow(&b.lines, f.id, at, e, raw)
	b.lineRows++
}

// results adds the rows of the command results of the piece just parsed.
func (b *batch) results(f *file) {
	for i := range f.done {
		b.wait(f, &f.done[i], 0, "done")
	}
	f.done = nil
}

func (b *batch) wait(f *file, w *waitrec.Record, seq uint16, rec string) {
	if !b.waitSeen[f] {
		b.waitSeen[f] = true
		b.waitTok = append(b.waitTok, part(f, w.Line))
	}
	waitRow(&b.waits, f, w, seq, rec)
	b.waitRows++
}

func (b *batch) reset() {
	*b = batch{}
}

// token joins the parts: an insert of one file's piece is "file_id:first line"; a longer list is hashed.
func token(parts []string) string {
	t := strings.Join(parts, ",")
	if len(t) <= 512 {
		return t
	}
	s := sha256.Sum256([]byte(t))
	return "sha256:" + hex.EncodeToString(s[:])
}

// flush sends the batch: raw, then events, event_lines and wait_calls, then the files rows, each retried with the same
// token until the server takes it. A repeat of an insert the server has already applied is dropped by the token.
// ev_lines moves only in the clean files rows, after the wait_calls of those lines. A loader stopped in between leaves
// dirty rows, and the next start deletes all that went past ev_lines, in event_lines and wait_calls too. A loader that
// does not know wait_calls leaves them: it loads the lines again without them, so part of their wait_calls rows may be
// missing, or be there twice once a loader with the table sends lines they were left for. Whoever reads wait_calls finds
// that out by comparing them with events.
func (l *loader) flush() error {
	b := &l.batch
	if len(b.touched) == 0 && len(b.log) == 0 {
		return nil
	}
	if b.rawRows > 0 || b.evRows > 0 || b.waitRows > 0 {
		// the stored state of the files, marked dirty: a loader stopped before the clean rows below deletes
		// what went past it at its next start
		var dirty bytes.Buffer
		ver := l.nextVer()
		for _, f := range b.touched {
			fileRow(&dirty, f.committed(), ver, true)
		}
		if err := l.insert("files", fileColumns, &dirty, len(b.touched), fmt.Sprintf("files:v%d", ver), l.filesHeld(b.touched, gensOf(b.touched))); err != nil {
			return err
		}
	}
	for _, t := range []struct {
		name, columns string
		rows          *bytes.Buffer
		n             int
		token         []string
	}{
		{"raw", rawColumns, &b.raw, b.rawRows, b.rawTok},
		{"events", eventColumns, &b.events, b.evRows, b.evTok},
		{"event_lines", lineColumns, &b.lines, b.lineRows, b.lineTok},
		{"wait_calls", waitColumns, &b.waits, b.waitRows, b.waitTok},
	} {
		if t.n == 0 {
			continue
		}
		if err := l.insert(t.name, t.columns, t.rows, t.n, token(t.token), l.genIs(b.touched...)); err != nil {
			return err
		}
	}
	if err := l.storeWaitCoverage(b); err != nil {
		return err
	}
	if err := l.reconcileBatch(); err != nil {
		return err
	}
	// the token of a files insert is its ver: a row of the same lines is new when the path or the size changed
	var files bytes.Buffer
	ver := l.nextVer()
	for _, f := range b.touched {
		fileRow(&files, f, ver, false)
	}
	// the clean rows only for files that still have this generation: the batch is in the tables only then
	if err := l.insert("files", fileColumns, &files, len(b.touched), fmt.Sprintf("files:v%d", ver), l.filesHeld(b.touched, gensOf(b.touched))); err != nil {
		return err
	}
	for _, f := range b.touched {
		f.commit()
	}
	if b.rawRows > 0 {
		l.st.rowsLoaded(l.now())
	}
	l.rawRows += b.rawRows
	l.evRows += b.evRows
	l.rawBytes += b.rawBytes
	b.reset()
	return nil
}

// storeWaitCoverage marks the files whose waits are all in wait_calls. tl only reads faster by the marks, so an insert
// the server refuses for good is left out: the tables it answers from go on loading.
func (l *loader) storeWaitCoverage(b *batch) error {
	var coverage bytes.Buffer
	coverageRows := 0
	coverageVer := l.nextVer()
	for _, f := range b.touched {
		if !f.waitFull || f.ingested != f.size || f.evLines < f.lines {
			continue
		}
		r := row{&coverage}
		r.num(f.id)
		r.num(f.gen)
		r.num(uint64(f.lines))
		r.num(uint64(waitrec.Version))
		r.last(strconv.FormatUint(coverageVer, 10))
		coverageRows++
	}
	if coverageRows == 0 {
		return nil
	}
	err := l.insert("wait_complete_files", "file_id, gen, lines, parser_ver, ver", &coverage, coverageRows,
		fmt.Sprintf("wait-complete:v%d", coverageVer), l.genIs(b.touched...))
	var refused *chError
	if !errors.As(err, &refused) {
		if err == nil {
			l.st.setWaitError("")
		}
		return err
	}
	if l.st.setWaitError(refused.Error()) {
		l.logf("insert wait_complete_files: %v (left out)", refused)
	}
	return nil
}

// insert sends rows in TSV under a dedup token; the server keeps only the rows where holds (genIs, filesHeld): a
// late insert of a stopped loader adds nothing after the next start's cleanup, nor the insert of a loader whose
// files another one has taken on.
func (l *loader) insert(table, columns string, body *bytes.Buffer, rows int, tok, where string) error {
	started := time.Now()
	defer func() {
		elapsed := time.Since(started)
		l.firstInsert += elapsed
		if l.feeding > 0 {
			l.firstInsertFeed += elapsed
		}
	}()
	q := fmt.Sprintf("INSERT INTO %s.%s (%s) SELECT * FROM input() WHERE %s FORMAT TabSeparated", l.cfg.db, table, columns, where)
	// wait_end_of_query: the answer, with its summary of written rows, comes once the insert is over
	settings := url.Values{"insert_deduplication_token": {tok}, "async_insert": {"0"}, "wait_end_of_query": {"1"}}
	if l.cfg.once && table == "events" {
		// the text index of a first load is built afterwards in one pass (--materialize): building it during
		// a large insert does not fit the server's memory
		settings.Set("exclude_materialize_skip_indexes_on_insert", "hay_ng")
	}
	data := body.Bytes()
	var written int64
	var refused error
	if err := l.retry("insert "+table, func() error {
		settings.Set("query_id", l.queryID())
		var err error
		written, err = l.srv.insert(context.Background(), q, bytes.NewReader(data), settings, 10*time.Minute)
		var answer *chError
		if table == "wait_complete_files" && errors.As(err, &answer) && answer.status/100 == 4 {
			refused, err = err, nil
		}
		return err
	}); err != nil {
		return err
	}
	if refused != nil {
		return refused
	}
	// written_rows counts the rows the materialized views write too: only events has them
	if table != "events" && written != int64(rows) {
		// rows the generation filter turned away: another loader has taken the files on; nothing more is
		// written, so no clean files row claims them
		return fmt.Errorf("insert %s: the server wrote %d of %d rows: a file of the batch has a newer generation, "+
			"another loader works on %s", table, written, rows, l.cfg.db)
	}
	return nil
}

// lag — bytes of complete lines in known files that the server has not confirmed, the files and their cut lines. How many
// lines a file has past the loaded ones is not known while it does not read: it is among the unread and holds no boundary.
func (l *loader) lag() (lag int64, n, cut int) {
	for _, f := range l.all {
		if f.gone {
			continue
		}
		n++
		complete := f.complete
		if f.stale {
			complete = f.ingested
		}
		lag += max(complete-f.ack.ingested, 0)
		cut += f.ack.cut
	}
	return lag, n, cut
}

func (l *loader) report() {
	l.st.set(l.lag())
}

// visitAll visits paths in order and queues those of files stored whole; a stop request ends it between files.
func (l *loader) visitAll(paths []string) error {
	sort.Strings(paths)
	for _, p := range paths {
		select {
		case <-l.stop:
			return errStopped
		default:
		}
		if l.dirs.isBlob(p) {
			l.blobs.queue[p] = true
			continue
		}
		if err := l.visit(p); err != nil {
			return err
		}
		started := time.Now()
		err := l.flushFull()
		l.firstFlushCheck += time.Since(started)
		if err != nil {
			return err
		}
		if l.cfg.once {
			if f := l.files[p]; f != nil {
				f.follow, f.parsed = nil, 0 // a first load keeps no parser: memory stays at one file
			}
		}
	}
	started := time.Now()
	err := l.settle()
	l.firstSettle += time.Since(started)
	return err
}
