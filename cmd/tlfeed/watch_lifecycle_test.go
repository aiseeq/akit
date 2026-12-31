package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type lifecycleWatcher struct{ dirs map[string]bool }

func (w *lifecycleWatcher) add(dir string)            { w.dirs[dir] = true }
func (w *lifecycleWatcher) remove(dir string)         { delete(w.dirs, dir) }
func (*lifecycleWatcher) drain() ([]watchEvent, bool) { return nil, false }
func (*lifecycleWatcher) active() bool                { return true }
func (*lifecycleWatcher) complete() bool              { return true }
func (*lifecycleWatcher) close()                      {}

func TestDirectoryWatchRemovedAndRecreated(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "task")
	nested := filepath.Join(dir, "codex", "sessions")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	w := &lifecycleWatcher{dirs: map[string]bool{}}
	d := &dirs{unread: map[string]string{}, known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{},
		polled: []string{dir, nested}, w: w,
		pats: [][]string{strings.Split(filepath.Join(root, "*", "codex", "sessions", "*.jsonl"), string(filepath.Separator))}}
	for _, p := range []string{root, dir, nested} {
		d.set(p, time.Time{})
		d.watch(p)
	}
	d.recent[dir], d.recent[nested] = time.Now(), time.Now()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	d.event(watchEvent{dir: root, name: "task", isDir: true, gone: true}, time.Now())
	for _, p := range []string{dir, nested} {
		if d.on[p] || w.dirs[p] {
			t.Errorf("removed directory remains watched: %s", p)
		}
		if _, ok := d.known[p]; ok {
			t.Errorf("removed directory remains known: %s", p)
		}
		if _, ok := d.recent[p]; ok {
			t.Errorf("removed directory remains recent: %s", p)
		}
	}
	if !slices.Equal(d.order, []string{root}) || len(d.polled) != 0 {
		t.Fatalf("folder queues after removal: order=%v polled=%v", d.order, d.polled)
	}
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := d.event(watchEvent{dir: root, name: "task", isDir: true}, time.Now()); len(got) != 0 {
		t.Fatalf("empty recreated folder produced paths %v", got)
	}
	if !d.on[dir] || !w.dirs[dir] || !d.on[nested] || !w.dirs[nested] {
		t.Fatalf("recreated tree not watched: on=%v watcher=%v", d.on, w.dirs)
	}
	if got := d.event(watchEvent{dir: nested, name: "rollout.jsonl"}, time.Now()); len(got) != 1 || got[0] != filepath.Join(nested, "rollout.jsonl") {
		t.Fatalf("file event after recreation = %v", got)
	}
}

func TestPollMissingDirectoryForgetsTree(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "missing")
	nested := filepath.Join(dir, "nested")
	w := &lifecycleWatcher{dirs: map[string]bool{}}
	d := &dirs{unread: map[string]string{}, known: map[string]time.Time{dir: {}, nested: {}}, recent: map[string]time.Time{dir: time.Now(), nested: time.Now()},
		on: map[string]bool{dir: true, nested: true}, order: []string{dir, nested}, polled: []string{dir, nested}, w: w}
	w.add(dir)
	w.add(nested)
	d.poll(dir, time.Now())
	if len(d.known)+len(d.on)+len(d.order)+len(d.polled)+len(w.dirs) != 0 {
		t.Fatalf("missing tree was not forgotten: known=%v on=%v order=%v polled=%v watcher=%v", d.known, d.on, d.order, d.polled, w.dirs)
	}
}

func TestPollOtherStatErrorKeepsWatch(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "loop")
	if err := os.Symlink("loop", dir); err != nil {
		t.Fatal(err)
	}
	w := &lifecycleWatcher{dirs: map[string]bool{dir: true}}
	d := &dirs{unread: map[string]string{}, known: map[string]time.Time{dir: {}}, recent: map[string]time.Time{}, on: map[string]bool{dir: true},
		order: []string{dir}, w: w, logf: func(string, ...any) {}}
	d.poll(dir, time.Now())
	if !d.on[dir] || !w.dirs[dir] {
		t.Fatalf("non-ENOENT stat error removed watch: on=%v watcher=%v", d.on, w.dirs)
	}
}

func TestPollWatchesRootMadeAgain(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	w := &lifecycleWatcher{dirs: map[string]bool{}}
	d := &dirs{unread: map[string]string{}, known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{}, roots: []string{root}, w: w}
	d.poll(root, time.Now())
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	d.poll(root, time.Now())
	if w.dirs[root] {
		t.Error("a root that is gone stays watched")
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	d.poll(root, time.Now())
	if !w.dirs[root] {
		t.Error("a root made again is not watched")
	}
}

// Folders that go while they are swept leave none of the others out.
func TestSweepPollsFoldersNextToGoneOnes(t *testing.T) {
	t.Parallel()
	for _, gone := range [][]int{{1}, {0, 1}, {1, 2}, {0, 3}, {4}} {
		for _, polled := range []bool{false, true} {
			base := t.TempDir()
			d := &dirs{unread: map[string]string{}, known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{}, w: noWatch{}}
			for i := range 5 {
				dir := filepath.Join(base, strconv.Itoa(i))
				d.set(dir, time.Time{})
				if slices.Contains(gone, i) {
					continue
				}
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			sweep := d.sweep
			if polled {
				d.polled, sweep = slices.Clone(d.order), d.sweepPolled
			}
			for range 5 {
				sweep(1, time.Now())
			}
			for dir, mt := range d.known {
				if mt.IsZero() {
					t.Errorf("gone %v, polled %t: %s left out", gone, polled, filepath.Base(dir))
				}
			}
		}
	}
}

// Every pass polls the folder of subagents of each open session, which most sessions do not have: a poll of a folder
// that was never there costs no walk over the known folders.
func TestPollOfFoldersThatWereNeverThereIsCheap(t *testing.T) {
	base := t.TempDir()
	d := &dirs{unread: map[string]string{}, known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{}, w: noWatch{}}
	for i := range 40_000 {
		dir := filepath.Join(base, strconv.Itoa(i))
		d.set(dir, time.Time{})
		d.watch(dir)
	}
	const polls = 3000 // each took milliseconds when it walked
	start := time.Now()
	for range polls {
		d.poll(filepath.Join(base, "0", "subagents"), start)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("%d polls of a folder that was never there take %s", polls, took)
	}
}

// The database knows transcripts of folders gone long ago, thousands of them: they are not taken into the sweep,
// which would drop them one at a time, and one made again is found by the poll of its parent.
func TestFoldersGoneBeforeTheStartAreNotSwept(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	d := newDirs(home, func(s string, args ...any) { t.Errorf(s, args...) })
	d.w = noWatch{}
	sessions := filepath.Join(home, ".local", "state", "worker", "job1", "codex", "sessions")
	day := filepath.Join(sessions, "2026", "11", "21")
	path := filepath.Join(day, "rollout-2026-11-21T23-52-00-01a172ac-0000-7000-8000-000000000001.jsonl")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	d.addFileDir(path, time.Now())
	for _, dir := range []string{day, filepath.Dir(day), filepath.Join(sessions, "2026")} {
		if _, ok := d.known[dir]; ok || d.on[dir] || slices.Contains(d.polled, dir) || slices.Contains(d.order, dir) {
			t.Errorf("a folder that is gone is swept: %s", dir)
		}
	}
	if _, ok := d.known[sessions]; !ok {
		t.Fatal("the folder above them is not known")
	}
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, path, nil)
	if err := os.Chtimes(sessions, time.Time{}, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := d.poll(sessions, time.Now()); !slices.Equal(got, []string{path}) {
		t.Errorf("after the folder is made again the poll gives %v", got)
	}
}
