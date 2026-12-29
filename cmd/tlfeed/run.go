package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	runtimepprof "runtime/pprof"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// fileCol — the position of each column of fileColumns.
var fileCol = func() map[string]int {
	m := map[string]int{}
	for i, name := range strings.Split(fileColumns, ",") {
		m[strings.TrimSpace(name)] = i
	}
	return m
}()

// textColumns — the columns of a files row whose text the loader keeps for as long as it runs.
var textColumns = []string{"path", "session", "parent", "name", "description", "cwd", "account", "agent_type", "parent_agent_id", "tool_use_id"}

// ownTexts gives a files row its own copies of the texts it keeps, one of each: a field of a row is a part of the
// whole row, and one kept would hold all of it in memory.
func ownTexts(r []string, seen map[string]string) {
	for _, name := range textColumns {
		c := fileCol[name]
		if c >= len(r) {
			continue // parseFileRow reports the short row
		}
		own, ok := seen[r[c]]
		if !ok {
			own = strings.Clone(r[c])
			seen[own] = own
		}
		r[c] = own
	}
}

// parseFileRow reads one row of the files table (columns in fileColumns order); dirty — rows past its lines may
// be in the tables.
func parseFileRow(home string, r []string) (f *file, ver uint64, dirty bool, err error) {
	if len(r) != strings.Count(fileColumns, ",")+1 {
		return nil, 0, false, fmt.Errorf("files row with %d fields", len(r))
	}
	p := &fields{row: r}
	c := func(name string) int { return fileCol[name] }
	f = &file{id: p.uint(c("file_id")), name: r[c("name")], size: int64(p.uint(c("size"))), ingested: int64(p.uint(c("ingested"))),
		lines: p.int(c("lines")), evLines: p.int(c("ev_lines")), mtime: p.time(c("mtime")), inode: p.uint(c("inode")),
		first: p.time(c("first_ts")), last: p.time(c("last_ts")), bad: p.int(c("bad")), tail: p.uint(c("tail")),
		gen: p.uint(c("gen")), ulLines: p.int(c("ul_lines")), ulSweep: p.uint(c("ul_sweep")) != 0, account: r[c("account")], elFrom: uint32(p.uint(c("el_from"))), cut: p.int(c("cut_lines")),
		stale: r[c("stale")] == "true"}
	f.start.at, f.start.lines = p.time(c("start_ts")), p.int(c("start_lines"))
	f.start.found = !f.start.at.IsZero()
	dirty = p.uint(c("dirty")) != 0
	ver = p.uint(c("ver"))
	if p.err != nil {
		return nil, 0, false, fmt.Errorf("files row: %w", p.err)
	}
	f.src = transcript.Source{Path: r[c("path")], ID: r[c("session")], ParentID: r[c("parent")], Description: r[c("description")],
		Agent: transcript.AgentMeta{Type: r[c("agent_type")], ParentAgent: r[c("parent_agent_id")], ToolUseID: r[c("tool_use_id")],
			Fork: r[c("is_fork")] == "true"}}
	f.kind, f.project = kindOf(home, f.src)
	f.cwd = r[c("cwd")]
	if transcriptdb.IsCodexKind(f.kind) && f.cwd == "" {
		f.cwd, f.metadataErr = transcript.CodexProjectCWD(f.src.Path)
	}
	f.setCodexExtProject()
	f.complete = f.ingested
	f.commit()
	return f, ver, dirty, nil
}

// start brings the loader to the state of the tables and lists every transcript; it returns the paths to look at.
func (l *loader) start() ([]string, error) {
	if err := l.lock(); err != nil {
		return nil, err
	}
	started := time.Now()
	if err := l.ensureSchema(); err != nil {
		return nil, err
	}
	l.firstSchema += time.Since(started)
	started = time.Now()
	if err := l.loadKnown(); err != nil {
		return nil, err
	}
	if err := l.loadKnownBlobs(); err != nil {
		return nil, err
	}
	l.firstKnown += time.Since(started)
	started = time.Now()
	if err := l.findAdopt(); err != nil {
		return nil, err
	}
	if err := l.findFill(); err != nil {
		return nil, err
	}
	l.firstAdoptScan += time.Since(started)
	started = time.Now()
	// the folders first: what comes into one after the listing is a change of its mtime
	l.dirs.watchClaude()
	l.dirs.learn(l.now())
	paths, err := l.listAll()
	if err != nil {
		return nil, err
	}
	l.firstList += time.Since(started)
	seen := map[string]bool{}
	for _, p := range paths {
		seen[p] = true
	}
	for _, f := range l.all {
		if !seen[f.src.Path] {
			paths = append(paths, f.src.Path) // known but not listed: gone, or renamed while the loader was down
		}
	}
	started = time.Now()
	l.preloadCWD(paths)
	l.firstCWDTime += time.Since(started)
	return paths, nil
}

// once loads everything there is and returns.
func (l *loader) once() error {
	var profileFile *os.File
	if l.cfg.cpuProfile != "" {
		var err error
		profileFile, err = os.Create(l.cfg.cpuProfile)
		if err != nil {
			return fmt.Errorf("create CPU profile: %w", err)
		}
		if err := runtimepprof.StartCPUProfile(profileFile); err != nil {
			_ = profileFile.Close()
			return fmt.Errorf("start CPU profile: %w", err)
		}
		defer func() {
			runtimepprof.StopCPUProfile()
			_ = profileFile.Close()
		}()
	}
	totalStarted := time.Now()
	passStart := l.now()
	prescanStarted := time.Now()
	paths, err := l.start()
	if err != nil {
		return err
	}
	prescan := time.Since(prescanStarted)
	l.logf("first pass over %d files (%d known in %s.files)", len(paths), len(l.all), l.cfg.db)
	visitStarted := time.Now()
	err = l.visitAll(paths)
	l.firstVisit += time.Since(visitStarted)
	l.firstCWD = nil
	reportStarted := time.Now()
	l.report()
	reportTime := time.Since(reportStarted)
	var completeTime, adoptTime time.Duration
	if err == nil {
		completeStarted := time.Now()
		l.completePass(passStart)
		completeTime = time.Since(completeStarted)
		adoptStarted := time.Now()
		if err = l.adoptWaits(0); err == nil {
			err = l.fillEventLines(0)
		}
		adoptTime = time.Since(adoptStarted)
	}
	if err == nil {
		err = l.sendAllBlobs()
	}
	total := time.Since(totalStarted)
	feed := max(l.firstLoad-l.firstInsertFeed, 0)
	other := max(total-prescan-feed-l.firstInsert, 0)
	visitOther := max(l.firstVisit-l.firstLoad-(l.firstInsert-l.firstInsertFeed), 0)
	visitRemainder := max(visitOther-l.firstStat-l.firstLookup-l.firstTail, 0)
	otherResidual := max(other-visitOther-reportTime-completeTime-adoptTime, 0)
	l.logf("first fill duration=%s prescan=%s feed=%s insert=%s other=%s", total.Round(time.Millisecond), prescan.Round(time.Millisecond), feed.Round(time.Millisecond), l.firstInsert.Round(time.Millisecond), other.Round(time.Millisecond))
	l.logf("first fill other: schema=%s known=%s adopt_scan=%s list=%s cwd_prefetch=%s visit=%s stat=%s lookup=%s source_read=%s describe=%s tail=%s visit_remainder=%s flush_check=%s settle=%s report=%s complete=%s adopt=%s residual=%s", l.firstSchema.Round(time.Millisecond), l.firstKnown.Round(time.Millisecond), l.firstAdoptScan.Round(time.Millisecond), l.firstList.Round(time.Millisecond), l.firstCWDTime.Round(time.Millisecond), visitOther.Round(time.Millisecond), l.firstStat.Round(time.Millisecond), l.firstLookup.Round(time.Millisecond), l.firstSourceRead.Round(time.Millisecond), l.firstDescribe.Round(time.Millisecond), l.firstTail.Round(time.Millisecond), visitRemainder.Round(time.Millisecond), l.firstFlushCheck.Round(time.Millisecond), l.firstSettle.Round(time.Millisecond), reportTime.Round(time.Millisecond), completeTime.Round(time.Millisecond), adoptTime.Round(time.Millisecond), otherResidual.Round(time.Millisecond))
	return err
}

// follow loads new lines every tick until stopped.
func (l *loader) follow() error {
	passStart := l.now()
	paths, err := l.start()
	if err != nil {
		return err
	}
	l.logf("following %d files (%d known in %s.files), inotify %t", len(paths), len(l.all), l.cfg.db, l.dirs.w.active())
	defer l.startFilesMerge()()
	defer l.startImageCut()()
	err = l.visitAll(paths)
	l.firstCWD = nil // the prefetch is for the first pass; later describes read the file
	if err != nil {
		return err
	}
	l.report()
	l.completePass(passStart)
	next := l.now().Add(l.cfg.rescan)
	t := time.NewTicker(l.cfg.tick)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return nil
		case <-t.C:
		}
		full := false
		if !l.now().Before(next) {
			full, next = true, l.now().Add(l.cfg.rescan)
		}
		if err := l.pass(full); err != nil {
			return err
		}
	}
}

// recentDirs — how long a folder whose mtime moved stays polled every pass.
const recentDirs = 15 * time.Minute

// pass looks at what may have changed: watched and recently changed folders, files with a parser, a slice of the
// rest (the sweep) and, when full, the whole listing; then it releases the parsers of files that went quiet.
// The queue of the watched folders is read once: what is written while the pass sends its batch waits in the kernel for
// the next one. A second visit for it would cost a second send, as busy sessions write all the time.
func (l *loader) pass(full bool) error {
	// The boundary of freshness: what was written before it is in the kernel queue when drain reads that.
	now := l.now()
	want := map[string]bool{}
	full = l.dirs.recovered(now) || full
	events, lost := l.dirs.w.drain()
	for _, e := range events {
		for _, p := range l.dirs.event(e, now) {
			want[p] = true
		}
	}
	for _, d := range l.dirs.hot(now, min(l.cfg.idle, recentDirs), l.held(want)) {
		for _, p := range l.dirs.poll(d, now) {
			want[p] = true
		}
	}
	for path := range l.unread {
		want[path] = true
	}
	l.sweepSlice(want, now)
	complete := l.listPass(full, lost, want)
	if err := l.visitAll(slices.Sorted(maps.Keys(want))); err != nil {
		return err
	}
	l.buf = nil // readPiece, or a longer line; most passes read a few kilobytes
	if err := l.refreshSubMetadata(); err != nil {
		return err
	}
	for f := range l.parsers {
		if f.follow != nil && now.Sub(f.grown) > l.cfg.idle {
			f.follow, f.parsed = nil, 0
		}
	}
	l.report()
	if complete && !l.needsFullList {
		l.completePass(now)
	}
	if err := l.adoptWaits(adoptBudget); err != nil {
		return err
	}
	if err := l.fillEventLines(fillBudget); err != nil {
		return err
	}
	l.buildPieces()
	return l.sendBlobs(blobPass)
}

func (l *loader) listPass(full, lost bool, want map[string]bool) bool {
	complete := !l.needsFullList
	if !full && !lost && !l.needsFullList {
		return complete
	}
	paths, err := l.listAll()
	if err != nil {
		l.logf("list transcripts: %v", err)
		l.st.setError(err.Error())
		l.needsFullList = true
		return false
	}
	l.needsFullList = false
	if l.errText == "" {
		l.st.setError("")
	}
	for _, p := range paths {
		want[p] = true
	}
	return true
}

// completePass records a conservative freshness boundary and the files that did not read. Changes to watched folders arrive through inotify;
// the pass takes the boundary before it synchronously drains the nonblocking fd, then visits those events,
// so complete lines written before the boundary are confirmed when lag is zero. Worker task folders outside inotify's recent 48-hour window are found
// only by the sweep, so this timestamp does not guarantee freshness for them (up to --sweep late).
func (l *loader) completePass(start time.Time) {
	maps.DeleteFunc(l.unread, func(path, _ string) bool {
		_, err := os.Stat(path)
		return transcript.Absent(err) // gone, maybe before the loader knew it: nothing visits it again
	})
	lag, _, _ := l.lag()
	l.st.completedPass(start, lag, l.unreadPaths())
}

// unreadPaths is the folders and the files that do not read; a folder stands for all below it.
func (l *loader) unreadPaths() map[string]string {
	out := maps.Clone(l.dirs.unread)
	maps.Copy(out, l.metaUnread)
	maps.Copy(out, l.unread)
	maps.DeleteFunc(out, func(path, _ string) bool {
		for dir := range l.dirs.unread {
			if strings.HasPrefix(path, dir+string(filepath.Separator)) {
				return true
			}
		}
		return false
	})
	return out
}

// held adds the files with a parser to want and returns the folders where their growth and their subagents show.
func (l *loader) held(want map[string]bool) []string {
	var extra []string
	for f := range l.parsers {
		p := f.src.Path
		if f.follow == nil || l.files[p] != f {
			delete(l.parsers, f)
			continue
		}
		want[p] = true
		extra = append(extra, filepath.Dir(p))
		if f.kind == "claude" {
			extra = append(extra, strings.TrimSuffix(p, ".jsonl"), filepath.Join(strings.TrimSuffix(p, ".jsonl"), "subagents"))
		}
	}
	sort.Strings(extra)
	return extra
}

// sweepSlice adds the next known files and folders to want, so that every file is looked at once per sweep period;
// the folders too, or, with inotify watching every folder given to it, the watched ones once per rescan period.
func (l *loader) sweepSlice(want map[string]bool, now time.Time) {
	part := func(n int, period time.Duration) int {
		return int(int64(n)*int64(l.cfg.tick)/int64(max(period, l.cfg.tick))) + 1
	}
	period := l.cfg.sweep
	if l.dirs.w.complete() {
		// the watched folders tell their changes; the others are swept within --sweep
		period = max(l.cfg.rescan, l.cfg.sweep)
		for _, p := range l.dirs.sweepPolled(part(len(l.dirs.polled), l.cfg.sweep), now) {
			want[p] = true
		}
	}
	for _, p := range l.dirs.sweep(part(len(l.dirs.order), period), now) {
		want[p] = true
	}
	n := len(l.all)
	for i := 0; i < part(n, l.cfg.sweep) && i < n; i++ {
		l.sweep = (l.sweep + 1) % n
		if f := l.all[l.sweep]; !f.gone {
			want[f.src.Path] = true
		}
	}
}

// lock takes the lock of the database before the first write; held by another loader — errLocked.
func (l *loader) lock() error {
	if l.cfg.lock == "" || l.lockFile != nil {
		return nil
	}
	var id string
	if err := l.retry("server id", func() error {
		var err error
		id, err = serverID(context.Background(), l.srv)
		return err
	}); err != nil {
		return err
	}
	f, err := takeLock(lockPath(l.cfg.lock, id, l.cfg.db))
	if err != nil {
		return err
	}
	l.lockFile = f
	return nil
}
