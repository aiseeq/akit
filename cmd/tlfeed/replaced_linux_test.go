package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
)

type replacementWatcher struct {
	watcher
	seen bool
	path string
}

func (w *replacementWatcher) drain() ([]watchEvent, bool) {
	events, lost := w.watcher.drain()
	for _, e := range events {
		if filepath.Join(e.dir, e.name) == w.path {
			w.seen = true
		}
	}
	return events, lost
}

// Deletion and creation both reach the real kernel watcher before a pass. The
// clock advances by the configured tick, without waiting for a wall clock.
func TestReplacedPath(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		for _, tick := range []time.Duration{time.Second, 5 * time.Second} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/tick-%s/restart-%t", kind, tick, restart), func(t *testing.T) {
					h := newHarness(t)
					path := claudePath(h.home)
					old, next := waitClaude(waitBase.Add(time.Hour)), waitClaude(waitBase)
					if kind == "codex" {
						path = rolloutPath(h.home)
						old, next = waitRollout(waitBase.Add(time.Hour)), waitRollout(waitBase)
					}
					write(t, path, old)
					l := h.loader(nil)
					l.cfg.tick, l.cfg.sweep = tick, 5*time.Minute
					base := time.Now()
					now := base
					l.now = func() time.Time { return now }
					watch := func(l *loader) *replacementWatcher {
						w, err := newWatcher(t.Logf)
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(w.close)
						w.add(filepath.Dir(path))
						wrapped := &replacementWatcher{watcher: w, path: path}
						l.dirs.w = wrapped
						return wrapped
					}
					initialWatch := watch(l)
					original := h.same(l, path)
					id := original.id
					fd, err := os.Open(path) // keep the old inode allocated
					if err != nil {
						t.Fatal(err)
					}
					defer fd.Close()
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if restart {
						l.dirs.w.close()
					}
					write(t, path, next)
					st, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					if original.inode == transcript.Inode(st) {
						t.Fatal("test needs distinct inodes")
					}
					if restart {
						l, paths := h.started(nil)
						l.cfg.tick, l.cfg.sweep = tick, 5*time.Minute
						l.now = func() time.Time { return now }
						watch(l)
						if err := l.visitAll(paths); err != nil {
							t.Fatal(err)
						}
						checkReplaced(t, h, l, path, id, old, next)
						now = now.Add(tick)
						h.pass(l)
						if !l.st.dbThrough.After(base) {
							t.Fatalf("db_through did not advance after restart: %v", l.st.dbThrough)
						}
					} else {
						now = now.Add(tick)
						h.pass(l)
						if !initialWatch.seen {
							t.Fatal("inotify did not report the replacement")
						}
						checkReplaced(t, h, l, path, id, old, next)
						if !l.st.dbThrough.After(base) {
							t.Fatalf("db_through did not advance: %v", l.st.dbThrough)
						}
					}
					// A later restart must select the current owner even if the older
					// id sorts last or has metadata to restore.
					l2 := h.loader(nil)
					checkReplaced(t, h, l2, path, id, old, next)
					now = now.Add(tick)
					l2.now = func() time.Time { return now }
					watch(l2)
					h.pass(l2)
					if !l2.st.dbThrough.After(base) {
						t.Fatalf("db_through did not advance: %v", l2.st.dbThrough)
					}
				})
			}
		}
	}
}

func checkReplaced(t *testing.T, h *harness, l *loader, path string, id uint64, old, next []byte) {
	t.Helper()
	f := h.same(l, path)
	if f.id == id {
		t.Fatalf("replacement reused file_id %d", id)
	}
	if got, dup := h.fake.rebuilt(id); got != string(old) || dup || bytes.Contains([]byte(got), next) {
		t.Fatalf("old raw changed or duplicated: got %q, duplicate=%t", got, dup)
	}
	if got := len(h.fake.latestFiles()); got != 2 {
		t.Fatalf("files rows = %d, want 2", got)
	}
}
