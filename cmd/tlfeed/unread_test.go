package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// A transcript that does not read holds nothing up, so the state file names it until it reads again or is gone.
func TestStateNamesUnreadTranscripts(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	h := newHarness(t)
	path := claudePath(h.home)
	known, unknown := filepath.Join(filepath.Dir(path), "22222222-3333-4444-8555-666666666666.jsonl"), filepath.Join(filepath.Dir(path), "33333333-3333-4444-8555-666666666666.jsonl")
	for _, p := range []string{path, known, unknown} {
		write(t, p, []byte(messageLine("before", "x")))
	}
	mode := func(p string, m os.FileMode) {
		t.Helper()
		if err := os.Chmod(p, m); err != nil {
			t.Fatal(err)
		}
	}
	mode(unknown, 0)
	l := h.loader(nil)
	l.st = newStatus(filepath.Join(t.TempDir(), "state.json"))
	state := func(want ...string) {
		t.Helper()
		if err := l.pass(false); err != nil {
			t.Fatal(err)
		}
		if err := l.st.write(time.Now()); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(l.st.path)
		if err != nil {
			t.Fatal(err)
		}
		var got transcriptdb.State
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Unread) != len(want) || got.DBThrough.IsZero() || got.Error != "" {
			t.Fatalf("state %s, want unread %q; log: %s", raw, want, h.log.String())
		}
		for i, f := range got.Unread {
			if f.Path != want[i] || f.Error != "permission denied" {
				t.Fatalf("unread %+v, want %s", f, want[i])
			}
		}
	}
	// row checks the files row of known: size, time and inode are always those of the file
	row := func(stale bool) {
		t.Helper()
		st, err := os.Stat(known)
		if err != nil {
			t.Fatal(err)
		}
		got := h.fileRow(l.files[known].id)
		size, inode := got[fileCol["size"]], got[fileCol["inode"]]
		if size != strconv.FormatInt(st.Size(), 10) || inode != strconv.FormatUint(transcript.Inode(st), 10) || got[fileCol["stale"]] != strconv.FormatBool(stale) {
			t.Fatalf("files row: size %s, inode %s, stale %s; the file has %d and %d, want stale %v", size, inode, got[fileCol["stale"]], st.Size(), transcript.Inode(st), stale)
		}
	}
	state(unknown)
	row(false)
	appendTo(t, known, []byte(messageLine("after", "x")))
	mode(known, 0)
	state(known, unknown)
	state(known, unknown)
	row(true)
	mode(known, 0o600)
	state(unknown)
	h.same(l, known)
	row(false)
	// a new time and the same bytes: nothing to load once it reads again
	if err := os.Chtimes(known, time.Time{}, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	mode(known, 0)
	state(known, unknown)
	row(true)
	mode(known, 0o600)
	state(unknown)
	row(false)

	restart := func() {
		t.Helper()
		st := newStatus(l.st.path)
		st.forHome("")
		if st.unread != nil || st.dbThrough.IsZero() {
			t.Fatalf("after a restart: unread %v, boundary %v; want them unknown and kept", st.unread, st.dbThrough)
		}
		l = newLoader(l.cfg, l.srv, l.stop, l.log, st)
		l.dirs.w = noWatch{}
		paths, err := l.start()
		if err != nil {
			t.Fatal(err)
		}
		if err := l.visitAll(paths); err != nil {
			t.Fatal(err)
		}
	}
	// other bytes of the same length: the row has met the new time of the file, not its content
	data, err := os.ReadFile(known)
	if err != nil {
		t.Fatal(err)
	}
	write(t, known, bytes.Replace(data, []byte("after"), []byte("later"), 1))
	mode(known, 0)
	state(known, unknown)
	row(true)
	restart()
	state(known, unknown)
	row(true)
	mode(known, 0o600)
	restart()
	state(unknown)
	h.same(l, known)
	row(false)
	// a last line without its end: nothing to load once it reads again
	appendTo(t, known, []byte("{"))
	mode(known, 0)
	state(known, unknown)
	row(true)
	mode(known, 0o600)
	state(unknown)
	row(false)
	// lines that came while the loader was down do not hold the boundary of the others
	appendTo(t, known, []byte("}\n"+messageLine("more", "x")))
	mode(known, 0)
	restart()
	was := l.st.dbThrough
	state(known, unknown)
	row(true)
	if lag, _, _ := l.lag(); lag != 0 || !l.st.dbThrough.After(was) {
		t.Fatalf("an unread file: lag %d, the boundary went from %v to %v", lag, was, l.st.dbThrough)
	}
	// renamed while the loader was down: the same file goes on, no line twice
	id, moved := l.files[known].id, filepath.Join(filepath.Dir(path), "44444444-3333-4444-8555-666666666666.jsonl")
	mode(known, 0o600)
	if err := os.Rename(known, moved); err != nil {
		t.Fatal(err)
	}
	known = moved
	restart()
	state(unknown)
	if h.same(l, known); l.files[known].id != id {
		t.Fatalf("id %d after the rename, want %d", l.files[known].id, id)
	}
	row(false)
	// renamed, and a file of the same size that does not read took its path: the path is looked at first
	replaced := known
	known = filepath.Join(filepath.Dir(path), "55555555-3333-4444-8555-666666666666.jsonl")
	if data, err = os.ReadFile(replaced); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replaced, known); err != nil {
		t.Fatal(err)
	}
	write(t, replaced, data)
	mode(replaced, 0)
	state(unknown, replaced)
	if h.same(l, known); l.files[known].id != id {
		t.Fatalf("id %d after the replacement, want %d", l.files[known].id, id)
	}
	row(false)
	if err := os.Remove(replaced); err != nil {
		t.Fatal(err)
	}
	// gone while nobody looked, before the loader ever knew it
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	state()
}
