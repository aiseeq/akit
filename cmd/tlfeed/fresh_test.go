package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A loaded file that cannot be read when it grew loses its parser: the next one starts from the stored lines.
func TestUnreadablePieceDropsParser(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	l := h.loader(nil)
	f := l.files[path]
	if f.follow == nil {
		t.Fatal("no parser after a load")
	}
	appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f.size = st.Size()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if err := l.loadOnce(f); err != nil {
		t.Fatal(err)
	}
	if f.follow != nil || f.parsed != 0 || !f.stale {
		t.Fatalf("parser %v of %d bytes, stale %t", f.follow, f.parsed, f.stale)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.visitAll([]string{path}); err != nil {
		t.Fatal(err)
	}
	h.same(l, path)
	h.sameWaits(l, path)
}

// A file that grew while the loader was down: the first pass of a new one loads it before it records a boundary.
func TestStartLoadsGrownFilesBeforeBoundary(t *testing.T) {
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	h.loader(nil)
	appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
	stop := make(chan struct{})
	l := newLoader(config{home: h.home, db: "tq", tick: time.Hour, idle: time.Hour, sweep: time.Hour, rescan: time.Hour, batch: 32 << 20}, h.srv, stop, &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	done := make(chan error, 1)
	go func() { done <- l.follow() }()
	deadline := time.Now().Add(10 * time.Second)
	through := func() time.Time {
		l.st.mu.Lock()
		defer l.st.mu.Unlock()
		return l.st.dbThrough
	}
	for through().IsZero() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if through().IsZero() {
		t.Fatal("no boundary recorded")
	}
	h.same(l, path)
	h.sameWaits(l, path)
}

// Files that changed in one pass are all loaded in it, a slow large one before them or not.
func TestChangedFilesLoadInOnePass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	large := rolloutPath(h.home)
	var paths []string
	write(t, large, bytes.Repeat(waitRollout(waitBase), 200))
	for _, n := range []string{"b", "c", "d"} {
		p := filepath.Join(filepath.Dir(large), "rollout-z"+n+".jsonl")
		write(t, p, waitRollout(waitBase))
		paths = append(paths, p)
	}
	h.loader(nil)
	l, known := h.started(nil)
	if err := l.visitAll(known); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	l.now = func() time.Time { now = now.Add(time.Second); return now } // every look at the clock is late
	appendTo(t, large, bytes.Repeat(waitRollout(waitBase.Add(time.Hour)), 200))
	for _, p := range paths {
		appendTo(t, p, waitRollout(waitBase.Add(time.Hour)))
	}
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(paths, large) {
		h.same(l, p)
		h.sameWaits(l, p)
	}
	if l.st.dbThrough.IsZero() {
		t.Fatal("no boundary after a complete pass")
	}
}

// --once loads what is new in a file whose loaded lines have no wait rows.
func TestOnceLoadsFileKnownBeforeWaitRows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, waitRollout(waitBase))
	h.loader(nil)
	h.fake.set(func(f *fakeCH) { f.rows["wait_calls"] = nil })
	appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
	l := newLoader(config{home: h.home, db: "tq", once: true, batch: 32 << 20}, h.srv, make(chan struct{}), &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	if err := l.once(); err != nil {
		t.Fatal(err)
	}
	h.same(l, path)
	if n := len(h.fake.waitRows(l.files[path].id)); n != 9 {
		t.Fatalf("%d wait rows, want the 9 of the new lines", n)
	}
}

// A renamed file keeps its id and its wait rows: none is lost, none comes twice.
func TestRenamedFileKeepsWaitRows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old := rolloutPath(h.home)
	write(t, old, bytes.Repeat(waitRollout(waitBase), 20))
	h.loader(nil)
	path := filepath.Join(filepath.Dir(old), "rollout-renamed.jsonl")
	if err := os.Rename(old, path); err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, waitRollout(waitBase.Add(time.Hour)))
	l := h.loader(nil)
	h.same(l, path)
	h.sameWaits(l, path)
}

// A file cut while it could not be read is loaded again once it can be.
func TestTruncatedWhileUnreadable(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	h := newHarness(t)
	path := rolloutPath(h.home)
	write(t, path, bytes.Repeat(waitRollout(waitBase), 3))
	l := h.loader(nil)
	f := l.files[path]
	f.follow, f.parsed = nil, 0
	write(t, path, waitRollout(waitBase))
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if err := l.visitAll([]string{path}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.visitAll([]string{path}); err != nil {
		t.Fatal(err)
	}
	h.same(l, path)
	h.sameWaits(l, path)
	if f.stale {
		t.Fatal("still stale after it was read")
	}
}
