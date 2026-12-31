package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The tests here come from random lives of a transcript folder (files written, cut, rewritten, moved, deleted, with
// the loader stopped at any request) compared with the tables; each is the shortest life that showed a loss.

// said — a user message of a synthetic Claude transcript.
func said(at, text string) string {
	return `{"type":"user","timestamp":"` + at + `","message":{"role":"user","content":"` + text + `"}}` + "\n"
}

// stopAt closes stop once the fake has refused an insert into table.
func (h *harness) stopAt(table string, stop chan struct{}) {
	h.fake.set(func(f *fakeCH) { f.fail[table] = 1 << 30 })
	go func() {
		for h.fake.triedFailing(table) == 0 {
			time.Sleep(time.Millisecond)
		}
		close(stop)
	}()
}

// A transcript deleted and another one made at its path are two files, after a restart too: the new content is not
// taken for the old file rewritten, and the lines of the deleted one stay.
func TestRemadeFileAfterRestart(t *testing.T) {
	t.Parallel()
	for name, times := range map[string][2]string{"old-first": {"2026-11-20T10:00:00Z", "2026-11-20T12:00:00Z"}, "new-first": {"2026-11-20T12:00:00Z", "2026-11-20T10:00:00Z"}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			old, made := said(times[0], "the deleted one, longer than the other"), said(times[1], "the new one")
			write(t, path, []byte(old))
			l := h.loader(nil)
			oldID := l.files[path].id
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			h.pass(l)
			write(t, path, []byte(made))
			h.pass(l)
			newID := h.same(l, path).id
			for range 2 {
				l = h.loader(nil)
				if f := h.same(l, path); f.id != newID {
					t.Fatalf("id %d at the path after a restart, want %d", f.id, newID)
				}
				if got, dup := h.fake.rebuilt(oldID); got != old || dup {
					t.Fatalf("raw of the deleted file is %q, want %q", got, old)
				}
				if lag, n, _ := l.lag(); lag != 0 || n != 1 {
					t.Fatalf("lag %d of %d files, want 0 of 1", lag, n)
				}
			}
			if len(h.fake.deletes) != 0 {
				t.Fatalf("rows deleted: %v", h.fake.deletes)
			}
		})
	}
}

// The deleted file had taken a size past its loaded lines: its row must not hold the lag up for ever.
func TestRemadeFileHoldsNoLag(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(said("2026-11-20T10:00:00Z", "the deleted one")+`{"unfinished`))
	l := h.loader(nil)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	write(t, path, []byte(said("2026-11-20T12:00:00Z", "the new one")))
	h.pass(l)
	l = h.loader(nil)
	h.pass(l)
	if lag, _, _ := l.lag(); lag != 0 {
		t.Fatalf("lag %d with every line of the disk loaded", lag)
	}
}

// The answer to the row that gives a file its new generation is lost: sent again, it finds itself in the table and is
// not taken for the row of another loader.
func TestLostAnswerToNewGeneration(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(said("2026-11-20T10:00:00Z", "one")+said("2026-11-20T10:00:01Z", "two")))
	l := h.loader(nil)
	write(t, path, []byte(said("2026-11-20T10:00:00Z", "other")))
	h.fake.set(func(f *fakeCH) { f.lose["files"] = 1 })
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	h.same(l, path)
}

func extPath(home string) string {
	return filepath.Join(home, ".codex", "sessions", "2026", "11", "20", "rollout-2026-11-20T10-00-00-0199abcd-0000-7000-8000-000000000001.jsonl")
}

// A file renamed while its pieces are sent: what was sent is known by the bytes sent, so the file is found under its new
// path and is not loaded a second time.
func TestRenamedWhileSent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	var data strings.Builder
	for i := range 4 {
		data.WriteString(said("2026-11-20T10:00:0"+strconv.Itoa(i)+"Z", strings.Repeat("x", 20*i)))
	}
	write(t, path, []byte(data.String()))
	moved := filepath.Join(filepath.Dir(path), "99999999-2222-4333-8444-555555555555.jsonl")
	l, paths := h.started(nil)
	l.cfg.batch = 150 // a line a piece
	h.fake.set(func(f *fakeCH) {
		f.onQuery = func(q string) bool {
			if !strings.HasPrefix(q, "INSERT INTO tq.raw ") {
				return false
			}
			if err := os.Rename(path, moved); err != nil {
				t.Error(err)
			}
			return true
		}
	})
	if err := l.visitAll(paths); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	h.pass(l)
	h.same(l, moved)
	if files := h.fake.latestFiles(); len(files) != 1 {
		t.Fatalf("%d files rows of one transcript: %v", len(files), files)
	}
}

// A folder that waits for its first transcript when the loader starts (a session root, a worker task whose rollout is
// not there yet): the transcript is found by the next pass, not by the hourly listing.
func TestFolderEmptyAtStart(t *testing.T) {
	t.Parallel()
	worker := filepath.Join(".local", "state", "worker")
	for name, dir := range map[string]string{
		"codex root":     filepath.Join(".codex", "sessions"),
		"worker task":    filepath.Join(worker, "job1"),
		"worker session": filepath.Join(worker, "job1", "codex", "sessions"),
		"worker day":     filepath.Join(worker, "job1", "codex", "sessions", "2026", "11", "20"),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if err := os.MkdirAll(filepath.Join(h.home, dir), 0o700); err != nil {
				t.Fatal(err)
			}
			l, paths := h.started(nil)
			l.cfg.sweep = time.Hour
			if err := l.visitAll(paths); err != nil {
				t.Fatal(err)
			}
			path := extPath(h.home)
			if strings.HasPrefix(dir, worker) {
				path = filepath.Join(h.home, worker, "job1", "codex", "sessions", "2026", "11", "20", filepath.Base(path))
			}
			write(t, path, extRollout("/work/a"))
			h.pass(l)
			h.same(l, path)
		})
	}
}

// A transcript moved over another one, or two that change places: each keeps its id, no line is in the tables twice, and
// the lines of the one that is no more stay.
func TestMovedOverKnownFile(t *testing.T) {
	t.Parallel()
	for _, swap := range []bool{false, true} {
		t.Run("swap-"+strconv.FormatBool(swap), func(t *testing.T) {
			h := newHarness(t)
			a := claudePath(h.home)
			b := filepath.Join(filepath.Dir(a), "99999999-2222-4333-8444-555555555555.jsonl")
			lines := map[string]string{a: said("2026-11-20T10:00:00Z", "the first"), b: said("2026-11-20T11:00:00Z", "the second one")}
			for path, data := range lines {
				write(t, path, []byte(data))
			}
			l := h.loader(nil)
			ids := map[string]uint64{a: l.files[a].id, b: l.files[b].id}
			tmp := filepath.Join(h.home, "tmp")
			steps := [][2]string{{b, a}}
			if swap {
				steps = [][2]string{{a, tmp}, {b, a}, {tmp, b}}
			}
			for _, s := range steps {
				if err := os.Rename(s[0], s[1]); err != nil {
					t.Fatal(err)
				}
			}
			h.pass(l)
			h.pass(l)
			if f := h.same(l, a); f.id != ids[b] {
				t.Errorf("id %d at the path, want the id %d of the file moved there", f.id, ids[b])
			}
			if swap {
				if f := h.same(l, b); f.id != ids[a] {
					t.Errorf("id %d at the other path, want %d", f.id, ids[a])
				}
			}
			for path, id := range ids {
				if got, dup := h.fake.rebuilt(id); got != lines[path] || dup {
					t.Errorf("raw of id %d is %q, want %q", id, got, lines[path])
				}
			}
			if n := len(h.fake.latestFiles()); n != 2 {
				t.Errorf("%d files rows, want 2", n)
			}
		})
	}
}

// A Codex home without a session for weeks: the first one of a new day is found by the next pass, not by the sweep.
func TestQuietCodexHomeIsWatched(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old := extPath(h.home)
	write(t, old, extRollout("/work/a"))
	long := time.Now().Add(-10 * recentTask)
	for p := old; p != h.home; p = filepath.Dir(p) {
		if err := os.Chtimes(p, long, long); err != nil {
			t.Fatal(err)
		}
	}
	h.loader(nil)
	l := newLoader(config{home: h.home, db: "tq", tick: time.Second, idle: time.Hour, sweep: time.Hour, rescan: time.Hour, batch: 32 << 20}, h.srv, h.stopOnUnknown(), &h.log, newStatus(""))
	w, err := newWatcher(l.logf)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	l.dirs.w = w
	paths, err := l.start()
	if err != nil {
		t.Fatal(err)
	}
	if err := l.visitAll(paths); err != nil {
		t.Fatal(err)
	}
	for range 5 { // the sweep of the few folders of this test has gone by
		h.pass(l)
	}
	l.dirs.polled, l.dirs.order = nil, nil // a sweep of thousands of folders is not at this one yet
	fresh := filepath.Join(h.home, ".codex", "sessions", "2026", "12", "24", filepath.Base(old))
	write(t, fresh, extRollout("/work/b"))
	h.pass(l)
	h.same(l, fresh)
}

// A transcript moved to a path where an empty one is followed keeps its id.
func TestMovedOverEmptyFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	empty := filepath.Join(filepath.Dir(path), "99999999-2222-4333-8444-555555555555.jsonl")
	write(t, path, []byte(said("2026-11-20T10:00:00Z", "one")))
	write(t, empty, nil)
	l := h.loader(nil)
	id := l.files[path].id
	if err := os.Rename(path, empty); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	h.pass(l)
	if f := h.same(l, empty); f.id != id || len(h.fake.latestFiles()) != 1 {
		t.Fatalf("id %d in %d files rows, want %d in one", f.id, len(h.fake.latestFiles()), id)
	}
}

// Two transcripts with the same start, one gone, the other moved to its path: the other keeps its id there.
func TestCopyMovedToThePathOfTheFirst(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		t.Run("restart-"+strconv.FormatBool(restart), func(t *testing.T) {
			h := newHarness(t)
			path := claudePath(h.home)
			other := filepath.Join(filepath.Dir(path), "99999999-2222-4333-8444-555555555555.jsonl")
			one := said("2026-11-20T10:00:00Z", "one")
			write(t, path, []byte(one))
			write(t, other, []byte(one+said("2026-11-20T10:01:00Z", "two")))
			l := h.loader(nil)
			first, id := l.files[path].id, l.files[other].id
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			h.pass(l)
			if err := os.Rename(other, path); err != nil {
				t.Fatal(err)
			}
			if restart {
				l = h.loader(nil)
			}
			h.pass(l)
			if f := h.same(l, path); f.id != id {
				t.Fatalf("id %d, want %d", f.id, id)
			}
			if got, dup := h.fake.rebuilt(first); got != one || dup {
				t.Fatalf("raw of the deleted one is %q", got)
			}
		})
	}
}

// A transcript moved and written anew in one pass is another file; moved back to the path of the first while the loader
// is stopped, it stays the same one.
func TestWrittenAnewAndMovedBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	other := filepath.Join(filepath.Dir(path), "99999999-2222-4333-8444-555555555555.jsonl")
	was := said("2026-11-20T10:00:00Z", "one") + said("2026-11-20T10:01:00Z", "two")
	write(t, path, []byte(was))
	l := h.loader(nil)
	first := l.files[path].id
	if err := os.Rename(path, other); err != nil {
		t.Fatal(err)
	}
	write(t, other, []byte(said("2026-11-20T10:02:00Z", "three")))
	h.pass(l)
	id := h.same(l, other).id
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	l = h.loader(nil)
	h.pass(l)
	if f := h.same(l, path); f.id != id || id == first {
		t.Fatalf("id %d, want %d, not %d", f.id, id, first)
	}
	if got, dup := h.fake.rebuilt(first); got != was || dup {
		t.Fatalf("raw of the first one is %q", got)
	}
}

// A transcript written anew between two pieces of one load: the lines of the old content and those of the new one do
// not make one file.
func TestWrittenAnewWhileRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	var was, now strings.Builder
	for i := range 4 {
		at := "2026-11-20T10:00:0" + strconv.Itoa(i) + "Z"
		was.WriteString(said(at, strings.Repeat("x", 300)))
		now.WriteString(said(at, strings.Repeat("y", 300)))
	}
	write(t, path, []byte(was.String()))
	l, paths := h.started(nil)
	l.cfg.batch = 500 // a line a piece
	h.fake.set(func(f *fakeCH) {
		f.onQuery = func(q string) bool {
			if !strings.HasPrefix(q, "INSERT INTO tq.raw ") {
				return false
			}
			if err := os.WriteFile(path, []byte(now.String()), 0o600); err != nil {
				t.Error(err)
			}
			return true
		}
	})
	if err := l.visitAll(paths); err != nil {
		t.Fatal(err)
	}
	h.pass(l)
	h.pass(l)
	h.same(l, path)
}

// A loader stopped between two batches of a transcript, which has another path at the next start: the rest comes then.
func TestMovedWithLinesNotLoaded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(said("2026-11-20T10:00:00Z", "one")+said("2026-11-20T11:00:00Z", strings.Repeat("x", 300))))
	stop := make(chan struct{})
	l, paths := h.started(stop)
	l.cfg.batch = 150                                   // a line a piece
	h.fake.set(func(f *fakeCH) { f.pass["files"] = 2 }) // the two rows of the first line
	h.stopAt("files", stop)
	if err := l.visitAll(paths); !errors.Is(err, errStopped) {
		t.Fatalf("stopped load: %v", err)
	}
	h.fake.set(func(f *fakeCH) { f.fail["files"] = 0 })
	moved := filepath.Join(filepath.Dir(path), "99999999-2222-4333-8444-555555555555.jsonl")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	l = h.loader(nil)
	h.pass(l)
	h.same(l, moved)
}
