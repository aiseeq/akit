package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestStateNamesUnlistableFoldersAndRetries(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can list a folder of mode 0300")
	}
	h := newHarness(t)
	folder := filepath.Join(h.home, ".claude", "projects", "project")
	path := filepath.Join(folder, "transcript.jsonl")
	write(t, path, []byte(messageLine("before", "x")))
	if err := os.Chmod(folder, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	l := newLoader(config{home: h.home, db: "tq", tick: time.Second, idle: time.Hour, sweep: time.Second, rescan: time.Hour, batch: 32 << 20, once: true}, h.srv, h.stopOnUnknown(), &h.log, newStatus(filepath.Join(t.TempDir(), "state.json")))
	l.dirs.w = noWatch{}
	if _, err := l.start(); err != nil {
		t.Fatal(err)
	}
	if err := l.visitAll(nil); err != nil {
		t.Fatal(err)
	}
	if got := l.dirs.unread[folder]; got == "" {
		t.Fatalf("unread = %v; want folder %s", l.dirs.unread, folder)
	}
	l.completePass(l.now())
	if err := l.st.write(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := transcriptdb.CheckComplete(l.st.path, time.Now()); err == nil {
		t.Fatal("CheckComplete accepted a pass with an unlistable folder")
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.dirs.unread[folder]; ok {
		t.Fatalf("listed folder remains unread: %v", l.dirs.unread)
	}
	if l.files[path] == nil {
		t.Fatalf("transcript was not loaded after folder became readable: %s", path)
	}
}

func TestPassNamesUnlistableFolders(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can list a folder of mode 0300")
	}
	for _, full := range []bool{true, false} {
		name := "incremental pass"
		if full {
			name = "full pass"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			l, _ := h.started(nil)
			folder := filepath.Join(h.home, ".claude", "projects", "project")
			path := filepath.Join(folder, "transcript.jsonl")
			write(t, path, []byte(messageLine("before", "x")))
			if err := os.Chmod(folder, 0o300); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
			if err := l.pass(full); err != nil {
				t.Fatal(err)
			}
			if l.dirs.unread[folder] == "" {
				t.Fatalf("unread = %v; want %s", l.dirs.unread, folder)
			}
		})
	}
}

func TestFullListNamesUnlistableCodexAndBlobFolders(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can list a folder of mode 0300")
	}
	h := newHarness(t)
	codex := filepath.Join(h.home, ".codex", "sessions", "2026", "12", "29")
	blob := filepath.Join(h.home, ".claude", "projects", "project", "session", "tool-results")
	write(t, filepath.Join(codex, "rollout-test.jsonl"), []byte(messageLine("codex", "x")))
	write(t, filepath.Join(blob, "result.txt"), []byte("result"))
	for _, folder := range []string{codex, blob} {
		if err := os.Chmod(folder, 0o300); err != nil {
			t.Fatal(err)
		}
		folder := folder
		t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	}
	l := newLoader(config{home: h.home, db: "tq", tick: time.Second, idle: time.Hour, sweep: time.Second, rescan: time.Hour}, h.srv, h.stopOnUnknown(), &h.log, newStatus(""))
	_, err := l.listAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{codex, blob} {
		if l.dirs.unread[folder] == "" {
			t.Errorf("unread = %v; want folder %s", l.dirs.unread, folder)
		}
	}
}

// A transcript that does not read holds nothing up, so the state file names it until it reads again or is gone.
func TestStateNamesUnreadTranscripts(t *testing.T) {
	t.Parallel()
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

// The metadata of one subagent that does not read holds back that transcript only.
func TestUnreadableSubagentMetadataHoldsBackItsTranscriptOnly(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	h := newHarness(t)
	session := filepath.Join(h.home, ".claude", "projects", "project", "session")
	other := session + ".jsonl"
	sub := filepath.Join(session, "subagents", "agent-a1b2c3d4e5.jsonl")
	meta := strings.TrimSuffix(sub, ".jsonl") + ".meta.json"
	write(t, other, []byte(messageLine("parent", "x")))
	write(t, sub, []byte(messageLine("child", "x")))
	write(t, meta, []byte(`{"description":"task"}`))
	if err := os.Chmod(meta, 0); err != nil {
		t.Fatal(err)
	}
	l, _ := h.started(nil)
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	if l.files[other] == nil || l.st.err != "" || l.needsFullList {
		t.Fatalf("other transcript loaded %v, error of the base %q, list to repeat %v", l.files[other] != nil, l.st.err, l.needsFullList)
	}
	if got := l.unread[sub]; len(l.unread) != 1 || !strings.Contains(got, meta) {
		t.Fatalf("unread = %v; want %s with the metadata file named", l.unread, sub)
	}
	if err := os.Chmod(meta, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	if f := l.files[sub]; f == nil || f.src.Description != "task" || len(l.unread) != 0 {
		t.Fatalf("after the metadata reads: file %v, unread %v", f, l.unread)
	}
}

// Whatever a folder forbids, listing or entering, and wherever it is on the way to transcripts, it is named, alone and
// not with what is below it, and all of it is found when the folder reads again.
func TestFolderWithoutRightsIsNamedAndFoundAgain(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	for _, mode := range []os.FileMode{0, 0o300, 0o600} {
		for _, below := range []string{"", "project", "project/session", "project/session/subagents", "project/session/tool-results"} {
			for _, before := range []bool{true, false} { // the folder is there before the loader starts, or appears later
				t.Run(fmt.Sprintf("%o %s before=%v", mode, below, before), func(t *testing.T) {
					h := newHarness(t)
					root := filepath.Join(h.home, ".claude", "projects")
					session := filepath.Join(root, "project", "session")
					paths := []string{session + ".jsonl", filepath.Join(session, "subagents", "agent-a1b2c3d4e5.jsonl")}
					fill := func() {
						for _, path := range paths {
							write(t, path, []byte(messageLine("text", "x")))
						}
						write(t, filepath.Join(session, "tool-results", "result.txt"), []byte("result"))
					}
					folder := filepath.Join(root, below)
					forbid := func() {
						if err := os.Chmod(folder, mode); err != nil {
							t.Fatal(err)
						}
					}
					t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
					if before {
						fill()
						forbid()
					}
					l, _ := h.started(nil)
					if !before {
						fill()
						forbid()
					}
					if err := l.pass(false); err != nil {
						t.Fatal(err)
					}
					if got := l.unreadPaths(); len(got) != 1 || got[folder] == "" {
						t.Fatalf("unread %v; want only %s", got, folder)
					}
					if err := os.Chmod(folder, 0o700); err != nil {
						t.Fatal(err)
					}
					for range 2 {
						if err := l.pass(false); err != nil {
							t.Fatal(err)
						}
					}
					if got := l.unreadPaths(); len(got) != 0 {
						t.Fatalf("after the folder reads: unread %v", got)
					}
					for _, path := range paths {
						if l.files[path] == nil {
							t.Errorf("not loaded: %s", path)
						}
					}
					if !l.dirs.on[folder] {
						t.Errorf("the folder is not watched")
					}
				})
			}
		}
	}
}

func TestUnreadableFolderReplacedByFileIsForgotten(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	h := newHarness(t)
	folder := filepath.Join(h.home, ".claude", "projects", "project")
	write(t, filepath.Join(folder, "a.jsonl"), []byte(messageLine("text", "x")))
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	l, _ := h.started(nil)
	if len(l.unreadPaths()) != 1 {
		t.Fatalf("unread %v", l.unreadPaths())
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	write(t, folder, []byte("a file"))
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	if got := l.unreadPaths(); len(got) != 0 {
		t.Fatalf("unread %v", got)
	}
}

// The known transcripts of a folder that was closed later do not read either: the folder stands for them.
func TestFolderClosedLaterStandsForItsTranscripts(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	h := newHarness(t)
	folder := filepath.Join(h.home, ".claude", "projects", "project")
	paths := []string{filepath.Join(folder, "a.jsonl"), filepath.Join(folder, "b.jsonl")}
	for _, path := range paths {
		write(t, path, []byte(messageLine("text", "x")))
	}
	l, _ := h.started(nil)
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	for _, path := range paths {
		if err := l.visit(path); err != nil {
			t.Fatal(err)
		}
	}
	if got := l.unreadPaths(); len(l.unread) != 2 || len(got) != 1 || got[folder] == "" {
		t.Fatalf("unread %v of %v; want only %s", got, l.unread, folder)
	}
	l.dirs.unread[filepath.Join(folder, "session")] = "closed before the folder above it"
	if got := l.unreadPaths(); len(got) != 1 {
		t.Fatalf("unread %v; want only %s", got, folder)
	}
}

func TestOldCodexFolderIsWatchedWhenItReadsAgain(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	h := newHarness(t)
	day := filepath.Join(h.home, ".codex", "sessions", "2026", "01", "02")
	path := filepath.Join(day, "rollout-2026-01-02T03-04-05-0000aaaa-bbbb-7ccc-8ddd-eeeeffff0000.jsonl")
	write(t, path, []byte(messageLine("codex", "x")))
	old := time.Now().AddDate(0, -6, 0)
	for _, p := range []string{path, day, filepath.Dir(day), filepath.Dir(filepath.Dir(day))} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(day, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(day, 0o700) })
	l, _ := h.started(nil)
	if got := l.unreadPaths(); len(got) != 1 || got[day] == "" {
		t.Fatalf("unread %v; want %s", got, day)
	}
	if err := os.Chmod(day, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	if l.files[path] == nil || !l.dirs.on[day] {
		t.Fatalf("loaded %v, watched %v", l.files[path] != nil, l.dirs.on[day])
	}
}

// The metadata of a loaded subagent that does not read is named, also after a restart, and is taken once it reads.
func TestLateUnreadableSubagentMetadataIsNamedAndTaken(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			h := newHarness(t)
			sub := filepath.Join(h.home, ".claude", "projects", "project", "session", "subagents", "agent-a1b2c3d4e5.jsonl")
			meta := strings.TrimSuffix(sub, ".jsonl") + ".meta.json"
			write(t, sub, []byte(messageLine("child", "x")))
			l, _ := h.started(nil)
			if err := l.pass(true); err != nil { // the subagent is loaded without metadata
				t.Fatal(err)
			}
			write(t, meta, []byte(`{"description":"late","toolUseId":"call"}`))
			if err := os.Chmod(meta, 0); err != nil {
				t.Fatal(err)
			}
			if restart {
				l, _ = h.started(nil)
				if got := l.unreadPaths(); len(got) != 1 || got[sub] == "" { // the first freshness boundary comes before any pass
					t.Fatalf("unread after a restart = %v; want %s", got, sub)
				}
			}
			for range 2 {
				if err := l.pass(false); err != nil {
					t.Fatal(err)
				}
				if got := l.unreadPaths(); len(got) != 1 || !strings.Contains(got[sub], meta) {
					t.Fatalf("unread = %v; want %s with the metadata file named", got, sub)
				}
			}
			if err := os.Chmod(meta, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := l.pass(false); err != nil {
				t.Fatal(err)
			}
			if f := l.files[sub]; f.src.Description != "late" || f.src.Agent.ToolUseID != "call" || len(l.unreadPaths()) != 0 {
				t.Fatalf("source %+v, unread %v", f.src, l.unreadPaths())
			}
			if rows := h.fake.latestFiles(); len(rows) != 1 || rows[0][fileCol["description"]] != "late" || rows[0][fileCol["tool_use_id"]] != "call" {
				t.Fatalf("files rows %v", rows)
			}
		})
	}
}

// A subagent whose folder a file has replaced has no metadata to read.
func TestUnreadableSubagentMetadataOfReplacedFolderIsForgotten(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	h := newHarness(t)
	folder := filepath.Join(h.home, ".claude", "projects", "project", "session", "subagents")
	sub := filepath.Join(folder, "agent-a1b2c3d4e5.jsonl")
	write(t, sub, []byte(messageLine("child", "x")))
	l, _ := h.started(nil)
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	f := l.files[sub]
	f.metaFailed = true
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	write(t, folder, []byte("a file"))
	if filled, err := l.refreshSubMeta(f); filled || err != nil || f.metaFailed {
		t.Fatalf("filled %v, error %v, still failed %v", filled, err, f.metaFailed)
	}
}

// A loaded transcript whose folder was closed and then replaced by a file is gone, not unread.
func TestKnownTranscriptOfFolderReplacedByFileIsForgotten(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	h := newHarness(t)
	folder := filepath.Join(h.home, ".claude", "projects", "project")
	write(t, filepath.Join(folder, "a.jsonl"), []byte(messageLine("text", "x")))
	l, _ := h.started(nil)
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	if err := l.pass(true); err != nil {
		t.Fatal(err)
	}
	if len(l.unreadPaths()) != 1 {
		t.Fatalf("unread %v", l.unreadPaths())
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(folder, filepath.Join(h.home, "moved")); err != nil {
		t.Fatal(err)
	}
	write(t, folder, []byte("a file"))
	if err := l.pass(false); err != nil {
		t.Fatal(err)
	}
	if got := l.unreadPaths(); len(got) != 0 {
		t.Fatalf("unread %v", got)
	}
}

// The agent of a subagent is taken as a whole whatever was known of it, and a sidecar cut short takes nothing away.
func TestLateSubagentMetadataIsTakenWhole(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sub := filepath.Join(h.home, ".claude", "projects", "project", "session", "subagents", "agent-a1b2c3d4e5.jsonl")
	meta := strings.TrimSuffix(sub, ".jsonl") + ".meta.json"
	write(t, sub, []byte(messageLine("child", "x")))
	write(t, meta, []byte(`{"agentType":"kind"}`))
	l, _ := h.started(nil)
	for _, step := range []struct{ sidecar, description, call string }{
		{`{"agentType":"kind"}`, "", ""},
		{`{"agentType":"kind","toolUseId":"call"}`, "", "call"},
		{`{"agentType":`, "", "call"},
		{`{"agentType":"kind","toolUseId":"call","parentAgentId":"up","isFork":true,"description":"late"}`, "late", "call"},
	} {
		write(t, meta, []byte(step.sidecar))
		if err := l.pass(true); err != nil {
			t.Fatal(err)
		}
		f, rows := l.files[sub], h.fake.latestFiles()
		if f.src.Description != step.description || f.src.Agent.Type != "kind" || f.src.Agent.ToolUseID != step.call || len(rows) != 1 || rows[0][fileCol["tool_use_id"]] != step.call {
			t.Fatalf("after %s: source %+v, rows %v", step.sidecar, f.src, rows)
		}
	}
	if a := l.files[sub].src.Agent; a.ParentAgent != "up" || !a.Fork {
		t.Fatalf("agent %+v", a)
	}
}
