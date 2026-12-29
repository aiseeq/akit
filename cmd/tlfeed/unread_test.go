package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	state := func(want ...string) []transcriptdb.UnreadFile {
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
			if f.Path != want[i] || f.Error != "permission denied" || f.Since.IsZero() {
				t.Fatalf("unread %+v, want %s", f, want[i])
			}
		}
		return got.Unread
	}
	state(unknown)
	appendTo(t, known, []byte(messageLine("after", "x")))
	mode(known, 0)
	first := state(known, unknown)
	if again := state(known, unknown); !again[0].Since.Equal(first[0].Since) {
		t.Fatalf("the first failure moved from %v to %v", first[0].Since, again[0].Since)
	}
	mode(known, 0o600)
	state(unknown)
	h.same(l, known)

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
	restart()
	state(known, unknown)
	mode(known, 0o600)
	restart()
	state(unknown)
	h.same(l, known)
	// gone while nobody looked, before the loader ever knew it
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	state()
}
