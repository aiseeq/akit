package main

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

// dirs — the folders where transcripts appear. A folder's mtime changes when an entry is created, removed or
// renamed in it, so a folder whose mtime moved is listed again; inotify, when there is one, tells the same at once.
type dirs struct {
	pats   [][]string // segments of transcript.SourcePatterns
	roots  []string
	claude string
	known  map[string]time.Time // folder → mtime when last listed; zero — not stat'ed yet
	recent map[string]time.Time // folders whose mtime moved lately: polled every pass
	order  []string             // the folders of known in the order they became known: the sweep goes over them in turn
	next   int
	// on — folders given to the watcher; polled — known folders that were not, swept in turn on their own
	on     map[string]bool
	polled []string
	pnext  int
	worker string // the worker tree: tasks of codex sessions
	// codexRoots — the Codex session folders outside worker (transcript.CodexRoots), globs; codexBases — the
	// folder of each before its first glob character, polled and watched as a root
	codexRoots, codexBases []string
	blobs                  []string // blobPatterns: files stored whole
	w                      watcher
	logf                   func(string, ...any)
	now                    func() time.Time
	unread                 map[string]string // folders that cannot be listed and entered, with the reason
}

// recentTask — a worker task whose transcript changed within it has its session folders watched; the folders of
// older tasks (thousands, most never written again) are found changed by the sweep.
const recentTask = 48 * time.Hour

// watch gives a folder to the watcher once.
func (d *dirs) watch(dir string) {
	if !d.on[dir] {
		d.on[dir] = true
		d.w.add(dir)
	}
}

// forget drops a folder that is gone, with those below it. Every pass polls folders that were never there (the
// subagents of a session that has none): they must cost no walk over all the known ones.
func (d *dirs) forget(dir string) {
	if _, known := d.known[dir]; !known && !d.on[dir] {
		return
	}
	below := dir + string(filepath.Separator)
	under := func(p string) bool { return p == dir || strings.HasPrefix(p, below) }
	for p := range d.on {
		if under(p) {
			d.w.remove(p)
			delete(d.on, p)
		}
	}
	for p := range d.known {
		if under(p) {
			delete(d.known, p)
			delete(d.recent, p)
		}
	}
	d.order, d.next = sweepWithout(d.order, d.next, under)
	d.polled, d.pnext = sweepWithout(d.polled, d.pnext, under)
}

// sweepWithout takes the gone folders out of a sweep, which goes on with the folder that was to be next.
func sweepWithout(order []string, at int, gone func(string) bool) ([]string, int) {
	left := at
	for i, dir := range order {
		if i <= at && gone(dir) {
			left--
		}
	}
	return slices.DeleteFunc(order, gone), left
}

// activate watches the session folders of the worker task of a transcript that changed lately: its folder and
// those above it up to codex/sessions, so a session on a new day or month of the task is seen at once. Below a
// Codex root outside worker, the folders up to its base are watched the same way.
func (d *dirs) activate(path string) {
	sep := string(filepath.Separator)
	for _, base := range d.codexBases {
		if !strings.HasPrefix(path, base+sep) {
			continue
		}
		for dir := filepath.Dir(path); strings.HasPrefix(dir, base+sep); dir = filepath.Dir(dir) {
			if _, ok := d.known[dir]; ok {
				d.watch(dir)
			}
		}
		return
	}
	sessions := sep + filepath.Join("codex", "sessions")
	for dir := filepath.Dir(path); strings.HasPrefix(dir, d.worker+sep); dir = filepath.Dir(dir) {
		rel := strings.TrimPrefix(dir, d.worker)
		if !strings.Contains(rel+sep, sessions+sep) {
			return
		}
		if _, ok := d.known[dir]; ok {
			d.watch(dir)
		}
	}
}

// sweepPolled polls the next n of the folders not watched.
func (d *dirs) sweepPolled(n int, now time.Time) []string {
	var out []string
	for i := 0; i < n && i < len(d.polled); i++ {
		d.pnext = (d.pnext + 1) % len(d.polled)
		if dir := d.polled[d.pnext]; !d.on[dir] {
			out = append(out, d.poll(dir, now)...)
		}
	}
	return out
}

// set records the mtime of a folder.
func (d *dirs) set(dir string, mt time.Time) {
	if _, ok := d.known[dir]; !ok {
		d.order = append(d.order, dir)
	}
	d.known[dir] = mt
}

// sweep polls the next n known folders: a change the watches and the hot folders missed is found within a sweep.
func (d *dirs) sweep(n int, now time.Time) []string {
	var out []string
	for i := 0; i < n && i < len(d.order); i++ {
		d.next = (d.next + 1) % len(d.order)
		out = append(out, d.poll(d.order[d.next], now)...)
	}
	return out
}

// newDirs reads the Codex roots of home once: a change of transcript.CodexRootsFile takes a restart. A line of it
// that cannot be used is logged, the others are followed.
func newDirs(home string, logf func(string, ...any)) *dirs {
	d := &dirs{known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{}, unread: map[string]string{}, logf: logf, now: time.Now}
	patterns := transcript.SourcePatterns(home, true, true)
	roots, err := transcript.CodexRoots(home)
	if err != nil {
		logf("%v", err)
	}
	d.codexRoots = roots
	for _, root := range roots {
		patterns = append(patterns, transcript.CodexRolloutPattern(root))
		if base := transcript.CodexRootBase(root); !slices.Contains(d.codexBases, base) {
			d.codexBases = append(d.codexBases, base)
		}
	}
	d.blobs = blobPatterns(home)
	for _, p := range slices.Concat(patterns, d.blobs) {
		d.pats = append(d.pats, strings.Split(p, string(filepath.Separator)))
	}
	d.claude = filepath.Join(home, ".claude", "projects")
	d.worker = filepath.Join(home, ".local", "state", "worker")
	d.roots = append([]string{d.claude, d.worker}, d.codexBases...)
	return d
}

// match: full — path is a transcript name or a file stored whole; prefix — a folder on the way to one.
func (d *dirs) match(path string) (full, prefix bool) {
	segs := strings.Split(path, string(filepath.Separator))
	for _, p := range d.pats {
		if len(segs) > len(p) {
			continue
		}
		ok := true
		for i, s := range segs {
			if m, err := filepath.Match(p[i], s); err != nil || !m {
				ok = false
				break
			}
		}
		if ok && len(segs) == len(p) {
			full = true
		} else if ok {
			prefix = true
		}
	}
	return full, prefix
}

// addFileDir registers the folders above a known transcript, up to its root; they are not listed now: the
// transcripts in them are already known. mt — the transcript's mtime, zero when not known yet.
func (d *dirs) addFileDir(path string, mt time.Time) {
	recent := !mt.IsZero() && d.now().Sub(mt) < recentTask
	defer func() {
		if recent {
			d.activate(path)
		}
	}()
	for dir, top := filepath.Dir(path), false; !top; dir = filepath.Dir(dir) {
		top = d.isRoot(dir) // the folders above a root hold no transcripts
		if _, ok := d.known[dir]; ok {
			break
		}
		if _, prefix := d.match(dir); !prefix {
			break
		}
		// the mtime now: a change after the listing that found the file is seen by the next poll; a folder that
		// cannot be stat'ed stays zero and is listed by the first poll that can
		st, err := os.Stat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			// the database keeps the transcripts of folders gone long ago; made again, it is seen in its parent, and a
			// root by the poll of the roots
			continue
		}
		if err != nil {
			d.failed(dir, err)
			d.set(dir, time.Time{})
		} else {
			d.set(dir, st.ModTime())
		}
		if d.watched(dir, path) {
			d.watch(dir)
		} else {
			d.polled = append(d.polled, dir)
		}
	}
}

// watched — folders inotify watches from the start: the roots, the Claude project tree (a few thousand folders: new
// sessions and subagents appear there, appends go to the transcripts in them) and the session tree of a Codex home, a
// folder a day, where a session may come after weeks without one (a root with globs is a home a run: only those that
// changed lately). In the worker tree the folders from codex/sessions down are watched only for a task that changed
// lately (activate); the task folders above them only when they appear while the loader runs.
func (d *dirs) watched(dir, _ string) bool {
	sep := string(filepath.Separator)
	return strings.HasPrefix(dir+sep, d.claude+sep) || d.isRoot(dir) || slices.ContainsFunc(d.codexRoots, func(root string) bool {
		return transcript.CodexRootBase(root) == root && strings.HasPrefix(dir, root+sep)
	})
}

func (d *dirs) isRoot(dir string) bool { return slices.Contains(d.roots, dir) }

// failed notes a folder that cannot be read; one that is gone is not an error: transcripts come and go. A path that
// cannot be looked at because of a folder above it is not at fault, that folder is.
func (d *dirs) failed(dir string, err error) {
	if transcript.Absent(err) {
		return
	}
	for up := filepath.Dir(dir); up != dir; up = filepath.Dir(dir) {
		if _, upErr := transcript.ReadFolder(up); upErr == nil {
			break
		} else if transcript.Absent(upErr) {
			return
		} else {
			dir, err = up, upErr
		}
	}
	if d.unread[dir] == "" {
		d.logf("%v", err)
	}
	d.unread[dir] = reason(dir, err)
}

// recovered tells whether a folder that could not be read reads now: what is in it, however deep, is found by a full
// list, and the folder itself is listed and watched anew.
func (d *dirs) recovered(now time.Time) bool {
	again := false
	for _, dir := range slices.Sorted(maps.Keys(d.unread)) {
		_, err := transcript.ReadFolder(dir)
		switch {
		case transcript.Absent(err):
			delete(d.unread, dir)
			d.forget(dir)
			continue
		case err != nil:
			d.unread[dir] = reason(dir, err)
			continue
		}
		delete(d.unread, dir)
		again = true
		d.set(dir, time.Time{})
		d.recent[dir] = now
		if d.on[dir] || d.watched(dir, "") { // the watch may have been refused
			delete(d.on, dir)
			d.watch(dir)
		}
	}
	return again
}

// reason is err without the path when it names that one.
func reason(path string, err error) string {
	if pathErr := (*fs.PathError)(nil); errors.As(err, &pathErr) && pathErr.Path == path {
		err = pathErr.Err
	}
	return err.Error()
}

// glob lists the entries of a pattern below the Claude tree; an error (a home with pattern characters) is logged,
// and the listing of the sources finds the transcripts all the same.
func (d *dirs) glob(pat string) []string {
	found, err := filepath.Glob(filepath.Join(d.claude, pat))
	if err != nil {
		d.logf("list %s: %v", filepath.Join(d.claude, pat), err)
		return nil
	}
	return found
}

// watchClaude watches the folders of the Claude project tree that exist now.
func (d *dirs) watchClaude() {
	for _, pat := range []string{"*", filepath.Join("*", "*"), filepath.Join("*", "*", "subagents"), filepath.Join("*", "*", "tool-results")} {
		for _, p := range d.glob(pat) {
			if _, ok := d.known[p]; ok {
				continue
			}
			st, err := os.Stat(p)
			if err != nil {
				d.failed(p, err)
				continue
			}
			if st.IsDir() {
				d.set(p, st.ModTime())
				d.watch(p)
			}
		}
	}
	for _, r := range d.roots {
		if _, ok := d.known[r]; !ok {
			d.set(r, time.Time{})
		}
		d.watch(r)
	}
}

// learn registers the folders on the way to transcripts that hold none yet (a day or a task whose rollout is not
// written): the mtime of a folder nobody knows tells nothing. Only those changed lately: thousands of old tasks never
// got a rollout, and the full listing is enough for them.
func (d *dirs) learn(now time.Time) {
	old := func(mt time.Time) bool { return !mt.IsZero() && now.Sub(mt) > recentTask }
	for _, dir := range slices.Clone(d.order) {
		if old(d.known[dir]) {
			continue
		}
		entries, err := transcript.ReadFolder(dir)
		if err != nil {
			d.failed(dir, err)
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if _, known := d.known[p]; known || !e.IsDir() {
				continue
			}
			if st, err := e.Info(); err == nil && old(st.ModTime()) {
				continue
			}
			if _, prefix := d.match(p); prefix {
				d.appeared(p, now)
			}
		}
	}
}

// poll stats a folder; when its mtime moved since it was last listed, it is listed again and the transcripts in it
// are returned.
func (d *dirs) poll(dir string, now time.Time) []string {
	st, err := os.Stat(dir)
	if err != nil {
		d.failed(dir, err)
		delete(d.recent, dir)
		if errors.Is(err, fs.ErrNotExist) {
			d.forget(dir)
		}
		return nil
	}
	if !st.IsDir() {
		delete(d.recent, dir)
		return nil
	}
	was, ok := d.known[dir]
	d.set(dir, st.ModTime())
	if d.isRoot(dir) {
		d.watch(dir) // a root that was gone is back
	}
	if ok && was.Equal(st.ModTime()) {
		return nil
	}
	if now.Sub(st.ModTime()) < time.Hour {
		d.recent[dir] = st.ModTime()
	}
	return d.scan(dir, now)
}

// scan lists a folder: its transcripts, and those in its subfolders on the way to transcripts that were not known.
func (d *dirs) scan(dir string, now time.Time) []string {
	entries, err := transcript.ReadFolder(dir)
	if err != nil {
		d.failed(dir, err)
		return nil
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		full, prefix := d.match(p)
		switch {
		case e.IsDir() && prefix:
			if _, ok := d.known[p]; !ok {
				out = append(out, d.appeared(p, now)...)
			}
		case !e.IsDir() && full:
			out = append(out, p)
		}
	}
	return out
}

// appeared — a new folder on the way to transcripts: watched and listed now, as its entries may be there before
// the watch.
func (d *dirs) appeared(dir string, now time.Time) []string {
	st, err := os.Stat(dir)
	if err != nil {
		d.failed(dir, err)
		return nil
	}
	d.set(dir, st.ModTime())
	d.recent[dir] = st.ModTime()
	d.watch(dir)
	return d.scan(dir, now)
}

// event turns one inotify event into transcripts to look at.
func (d *dirs) event(e watchEvent, now time.Time) []string {
	p := filepath.Join(e.dir, e.name)
	if e.gone {
		d.forget(p)
		return nil
	}
	full, prefix := d.match(p)
	if e.isDir {
		if _, ok := d.known[p]; prefix && !ok {
			return d.appeared(p, now)
		}
		return nil
	}
	if full {
		return []string{p}
	}
	return nil
}

// hot — folders polled every pass: the roots, those whose mtime moved within idle, and the extra ones the
// caller names (folders of active transcripts). Without inotify the Claude project folders are polled too, so a
// new session in a quiet project is found within a pass.
func (d *dirs) hot(now time.Time, idle time.Duration, extra []string) []string {
	out := append([]string{}, d.roots...)
	for _, dir := range slices.Sorted(maps.Keys(d.recent)) {
		if now.Sub(d.recent[dir]) > idle {
			delete(d.recent, dir)
			continue
		}
		out = append(out, dir)
	}
	out = append(out, extra...)
	if !d.w.active() {
		out = append(out, d.glob("*")...)
	}
	return out
}
