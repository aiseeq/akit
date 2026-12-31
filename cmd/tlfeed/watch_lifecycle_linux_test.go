//go:build linux

package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestInotifyDirectoryWatchRemovedAndRecreated(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "task")
	nested := filepath.Join(dir, "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	w0, err := newWatcher(func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	w := w0.(*inotify)
	defer w.close()
	d := &dirs{unread: map[string]string{}, known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{}, w: w,
		pats: [][]string{strings.Split(filepath.Join(root, "*", "nested", "*.jsonl"), string(filepath.Separator))}}
	d.watch(root)
	for _, p := range []string{dir, nested} {
		d.set(p, time.Time{})
		d.watch(p)
	}
	if got := inotifyWatchCount(t, w.fd); got != 3 {
		t.Fatalf("initial inotify watches = %d, want 3", got)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if !waitDirectoryEvent(t, w, d, root, "task", true) {
		t.Fatal("directory removal event was not delivered")
	}
	if got := inotifyWatchCount(t, w.fd); got != 1 {
		t.Fatalf("watches after removal = %d, want root only", got)
	}
	if _, ok := d.known[dir]; ok || d.on[dir] {
		t.Fatalf("removed task retained in dirs: known=%v on=%v", d.known, d.on)
	}
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if !waitDirectoryEvent(t, w, d, root, "task", false) {
		t.Fatal("directory recreation event was not delivered")
	}
	if got := inotifyWatchCount(t, w.fd); got != 3 {
		t.Fatalf("watches after recreation = %d, want 3", got)
	}
	file := filepath.Join(dir, "nested", "rollout.jsonl")
	if err := os.WriteFile(file, []byte("line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events, _ := w.drain()
		for _, e := range events {
			if got := d.event(e, time.Now()); len(got) == 1 && got[0] == file {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("file event was not delivered from the recreated tree")
}

func waitDirectoryEvent(t *testing.T, w watcher, d *dirs, parent, name string, gone bool) bool {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events, _ := w.drain()
		for _, e := range events {
			if e.dir == parent && e.name == name && e.isDir && e.gone == gone {
				d.event(e, time.Now())
				return true
			}
		}
		time.Sleep(time.Millisecond)
	}
	return false
}

func inotifyWatchCount(t *testing.T, fd int) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("/proc/self/fdinfo", strconv.Itoa(fd)))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "inotify wd:")
}

func TestInotifyDirectoryRemovalEventKinds(t *testing.T) {
	t.Parallel()
	w := &inotify{dirs: map[int32]string{7: "/watched"}, wds: map[string]int32{}, events: map[watchEvent]bool{}}
	for _, tc := range []struct {
		mask uint32
		gone bool
	}{{syscall.IN_DELETE | syscall.IN_ISDIR, true}, {syscall.IN_MOVED_FROM | syscall.IN_ISDIR, true}, {syscall.IN_CREATE | syscall.IN_ISDIR, false}} {
		name := []byte("entry\x00")
		buf := make([]byte, syscall.SizeofInotifyEvent+len(name))
		binary.NativeEndian.PutUint32(buf, 7)
		binary.NativeEndian.PutUint32(buf[4:], tc.mask)
		binary.NativeEndian.PutUint32(buf[12:], uint32(len(name)))
		copy(buf[syscall.SizeofInotifyEvent:], name)
		w.collect(buf)
		if len(w.order) != 1 || w.order[0].gone != tc.gone {
			t.Fatalf("mask %#x yielded events %v, want gone=%t", tc.mask, w.order, tc.gone)
		}
		w.order, w.events = nil, map[watchEvent]bool{}
	}
}

// A folder made, removed and made again between two looks is there.
func TestInotifyFolderMadeAgainBetweenDrains(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	w, err := newWatcher(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	w.add(root)
	dir := filepath.Join(root, "task")
	for _, f := range []func(string, os.FileMode) error{os.Mkdir, func(p string, _ os.FileMode) error { return os.Remove(p) }, os.Mkdir} {
		if err := f(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	events, _ := w.drain()
	if len(events) != 3 || events[2].gone {
		t.Fatalf("events %v, want the folder made last", events)
	}
}

// The kernel keeps the watch of a folder moved away, as it does that of a deleted btrfs subvolume: it must be removed.
func TestInotifyUnwatchesFolderMovedAway(t *testing.T) {
	t.Parallel()
	root, away := t.TempDir(), t.TempDir()
	dir := filepath.Join(root, "task")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w0, err := newWatcher(t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	w := w0.(*inotify)
	defer w.close()
	d := &dirs{unread: map[string]string{}, known: map[string]time.Time{}, recent: map[string]time.Time{}, on: map[string]bool{}, w: w}
	d.watch(root)
	d.watch(dir)
	if err := os.Rename(dir, filepath.Join(away, "task")); err != nil {
		t.Fatal(err)
	}
	if !waitDirectoryEvent(t, w, d, root, "task", true) {
		t.Fatal("the move was not seen")
	}
	if got := inotifyWatchCount(t, w.fd); got != 1 {
		t.Fatalf("watches after the move = %d, want the root only", got)
	}
}
