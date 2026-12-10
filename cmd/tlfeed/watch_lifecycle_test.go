package main

import (
	"os"
	"path/filepath"
	"slices"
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
	root := t.TempDir()
	dir := filepath.Join(root, "task")
	nested := filepath.Join(dir, "codex", "sessions")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	w := &lifecycleWatcher{dirs: map[string]bool{}}
	d := &dirs{known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{},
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
	base := t.TempDir()
	dir := filepath.Join(base, "missing")
	nested := filepath.Join(dir, "nested")
	w := &lifecycleWatcher{dirs: map[string]bool{}}
	d := &dirs{known: map[string]time.Time{dir: {}, nested: {}}, recent: map[string]time.Time{dir: time.Now(), nested: time.Now()},
		on: map[string]bool{dir: true, nested: true}, order: []string{dir, nested}, polled: []string{dir, nested}, w: w}
	w.add(dir)
	w.add(nested)
	d.poll(dir, time.Now())
	if len(d.known)+len(d.on)+len(d.order)+len(d.polled)+len(w.dirs) != 0 {
		t.Fatalf("missing tree was not forgotten: known=%v on=%v order=%v polled=%v watcher=%v", d.known, d.on, d.order, d.polled, w.dirs)
	}
}

func TestPollOtherStatErrorKeepsWatch(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "loop")
	if err := os.Symlink("loop", dir); err != nil {
		t.Fatal(err)
	}
	w := &lifecycleWatcher{dirs: map[string]bool{dir: true}}
	d := &dirs{known: map[string]time.Time{dir: {}}, recent: map[string]time.Time{}, on: map[string]bool{dir: true},
		order: []string{dir}, w: w, logf: func(string, ...any) {}}
	d.poll(dir, time.Now())
	if !d.on[dir] || !w.dirs[dir] {
		t.Fatalf("non-ENOENT stat error removed watch: on=%v watcher=%v", d.on, w.dirs)
	}
}
