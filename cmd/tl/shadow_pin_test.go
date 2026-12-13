package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aiseeq/akit/proc"
	"github.com/aiseeq/akit/session"
)

// nameLiveSession registers name as a live session of this process that runs session id; a later call moves the name.
func nameLiveSession(t *testing.T, home, name, id string) {
	t.Helper()
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(session.Info{Pid: os.Getpid(), SessionID: id, ProcStart: stat.Start, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", os.Getpid())), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// shadowAfterMove answers args through backend, lets move change what the arguments name, and then runs the repeat
// of the answer in this process.
func shadowAfterMove(t *testing.T, e env, serverURL, backend string, args []string, move func()) shadowRecord {
	t.Helper()
	spec, code := shadowAnswer(t, e, serverURL, backend, args)
	if code != 0 {
		t.Fatalf("primary %s code=%d", backend, code)
	}
	if len(spec.Keys) == 0 {
		t.Fatal("the answer found nothing: the test compares nothing")
	}
	move()
	return shadowRepeat(spec, e.home)
}

// shadowAnswer answers args through backend and returns what the repeat of the answer gets.
func shadowAnswer(t *testing.T, e env, serverURL, backend string, args []string) (shadowSpec, int) {
	t.Helper()
	keepMask(t)
	shadowCallEnv(t, e, serverURL, backend)
	var spec shadowSpec
	runs := 0
	old := shadowSpawner
	shadowSpawner = func(specPath, _, _ string) error {
		data, err := os.ReadFile(specPath)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &spec); err != nil {
			return err
		}
		runs++
		return removeSpec(specPath)
	}
	t.Cleanup(func() { shadowSpawner = old })
	code := start(args, e.now, io.Discard, io.Discard)
	if runs != 1 {
		t.Fatalf("repeats=%d, want 1", runs)
	}
	return spec, code
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A transcript whose file is gone is in the database alone: whenever it went, it is no difference.
func TestShadowRemovedTranscriptIsNoDifference(t *testing.T) {
	id := dbOtherSession[:8]
	forms := [][]string{
		{"--role", "all", "--max", "0", id},
		{"--grep", "no such text", id},
		{"--grep", "no such text"}, // the current session
		{id + ":2"},
		{"--all", "--role", "all", "--max", "0"},
		{"--all", "--grep", "PROJ-1234 и костыль", "--max", "0"},
	}
	for _, args := range forms {
		for _, when := range []string{"before the answer", "after the answer", "during the repeat"} {
			for _, backend := range []string{backendDB, backendFiles} {
				if backend == backendFiles && when == "during the repeat" {
					continue // the repeat reads no files
				}
				if backend == backendFiles && when == "before the answer" && args[0] != "--all" {
					continue // the files give no answer to repeat
				}
				t.Run(strings.Join(args, " ")+" "+when+" through "+backend, func(t *testing.T) {
					e, paths, unloaded := dbCorpus(t)
					srv := httptest.NewServer(newFakeCH(t, paths, unloaded))
					defer srv.Close()
					t.Setenv("CLAUDE_CODE_SESSION_ID", dbOtherSession)
					if when == "before the answer" {
						mustDo(t, os.Remove(paths[1]))
					}
					spec, _ := shadowAnswer(t, e, srv.URL, backend, args)
					if when == "after the answer" {
						mustDo(t, os.Remove(paths[1]))
					}
					if when == "during the repeat" {
						run := shadowRunFiles
						t.Cleanup(func() { shadowRunFiles = run })
						shadowRunFiles = func(opts options, e env, stdout, stderr io.Writer) int {
							code := run(opts, e, stdout, stderr)
							mustDo(t, os.Remove(paths[1]))
							return code
						}
					}
					if rec := shadowRepeat(spec, e.home); rec.Error != "" || rec.Diff != 0 {
						t.Fatalf("a removed transcript is a difference: %+v", rec)
					}
				})
			}
		}
	}
}

func TestShadowKeysOnDiskPathWithColon(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a:b", "s.jsonl")
	writeWorkFile(t, path, []string{"{}"})
	if got := keysOnDisk([]string{path + ":1", path + ".gone:1"}); len(got) != 1 || got[0] != path+":1" {
		t.Fatalf("keys on disk = %q", got)
	}
}

// A removed transcript hides nothing else: the repeat reports another event the files lack.
func TestShadowRemovedTranscriptKeepsOtherDifferences(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	spec, _ := shadowAnswer(t, e, srv.URL, backendDB, []string{"--all", "--role", "all", "--max", "0"})
	mustDo(t, os.Remove(paths[1]))
	data, err := os.ReadFile(paths[0])
	mustDo(t, err)
	lines := strings.SplitAfter(string(data), "\n")
	last := ch.files[0].events[len(ch.files[0].events)-1].ev.Line
	want := strings.Count(strings.Join(spec.Keys, "\n")+"\n", fmt.Sprintf("%s:%d\n", paths[0], last))
	lines[last-1] = "{}\n"
	mustDo(t, os.WriteFile(paths[0], []byte(strings.Join(lines, "")), 0o600))
	if rec := shadowRepeat(spec, e.home); rec.Diff != want || want == 0 || len(rec.OnlyDB) != want {
		t.Fatalf("diff = %+v, want %d events only in the database", rec, want)
	}
}

// The exit codes of the two backends part only over a removed transcript; an unreadable one is still there.
func TestShadowExitCodeDifference(t *testing.T) {
	args := []string{"--role", "all", "--max", "0", dbOtherSession[:8]}
	for _, backend := range []string{backendDB, backendFiles} {
		t.Run("through "+backend, func(t *testing.T) {
			e, paths, unloaded := dbCorpus(t)
			srv := httptest.NewServer(newFakeCH(t, paths, unloaded))
			defer srv.Close()
			spec, _ := shadowAnswer(t, e, srv.URL, backend, args)
			spec.PrimaryCode = exitNone
			if rec := shadowRepeat(spec, e.home); !strings.Contains(rec.Error, "exit ") {
				t.Fatalf("the exit codes differ, the record does not say so: %+v", rec)
			}
		})
	}
	t.Run("unreadable beside a removed one", func(t *testing.T) {
		e, paths, unloaded := dbCorpus(t)
		srv := httptest.NewServer(newFakeCH(t, paths, unloaded))
		defer srv.Close()
		mustDo(t, os.Remove(paths[1]))
		spec, _ := shadowAnswer(t, e, srv.URL, backendDB, []string{"--all", "--grep", "PROJ-1234 и костыль", "--max", "0"})
		mustDo(t, os.Chmod(paths[0], 0))
		if rec := shadowRepeat(spec, e.home); !strings.Contains(rec.Error, "exit 4 ") {
			t.Fatalf("the removed transcript hides the failed read: %+v", rec)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		e, paths, unloaded := dbCorpus(t)
		srv := httptest.NewServer(newFakeCH(t, paths, unloaded))
		defer srv.Close()
		spec, _ := shadowAnswer(t, e, srv.URL, backendDB, args)
		dir := filepath.Dir(paths[1])
		mustDo(t, os.Chmod(dir, 0))
		t.Cleanup(func() { mustDo(t, os.Chmod(dir, 0o700)) })
		if rec := shadowRepeat(spec, e.home); !strings.Contains(rec.Error, "exit ") || rec.Diff == 0 {
			t.Fatalf("an unreadable transcript counts as removed: %+v", rec)
		}
	})
}

// A session argument that names another transcript by the time the repeat runs does not move the repeat: it reads
// the transcript the answer read.
func TestShadowRepeatReadsTheSessionTheAnswerRead(t *testing.T) {
	const name = "synthetic-live"
	prefix := dbOtherSession[:8]
	forms := []struct {
		name string
		args []string
		// before names the other session, move then names the main one
		before, move func(t *testing.T, home string)
	}{
		{"live name", []string{"--role", "all", "--max", "0", name},
			func(t *testing.T, home string) { nameLiveSession(t, home, name, dbOtherSession) },
			func(t *testing.T, home string) { nameLiveSession(t, home, name, sessionID) }},
		{"REF by live name", []string{name + ":2"},
			func(t *testing.T, home string) { nameLiveSession(t, home, name, dbOtherSession) },
			func(t *testing.T, home string) { nameLiveSession(t, home, name, sessionID) }},
		{"id prefix", []string{"--role", "all", "--max", "0", prefix},
			func(*testing.T, string) {},
			func(t *testing.T, home string) { nameLiveSession(t, home, prefix, sessionID) }},
		{"current session", []string{"--role", "all", "--max", "0"},
			func(t *testing.T, _ string) { t.Setenv("CLAUDE_CODE_SESSION_ID", dbOtherSession) },
			func(t *testing.T, _ string) { t.Setenv("CLAUDE_CODE_SESSION_ID", sessionID) }},
	}
	for _, form := range forms {
		for _, backend := range []string{backendDB, backendFiles} {
			t.Run(form.name+" through "+backend, func(t *testing.T) {
				e, paths, unloaded := dbCorpus(t)
				srv := httptest.NewServer(newFakeCH(t, paths, unloaded))
				defer srv.Close()
				t.Setenv("CLAUDE_CODE_SESSION_ID", "")
				form.before(t, e.home)
				rec := shadowAfterMove(t, e, srv.URL, backend, form.args, func() { form.move(t, e.home) })
				if rec.Error != "" || rec.Diff != 0 || rec.FilesKeys != rec.DBKeys {
					t.Fatalf("repeat after the argument moved: %+v", rec)
				}
			})
		}
	}
}

func TestPinSessionsLeavesOtherArguments(t *testing.T) {
	pinned := map[string]string{"lead": "/p/a.jsonl", "id:lead": "/p/b.jsonl", "": "/p/c.jsonl"}
	cases := []struct {
		all        bool
		args, want []string
	}{
		{false, []string{"lead"}, []string{"/p/a.jsonl"}},
		{false, []string{"lead:7", "id:lead:8"}, []string{"/p/a.jsonl:7", "/p/b.jsonl:8"}},
		{false, []string{"other", "lead"}, []string{"other", "/p/a.jsonl"}},
		{false, nil, []string{"/p/c.jsonl"}},
		{true, nil, nil},
	}
	for _, c := range cases {
		got := pinSessions(options{all: c.all, args: c.args}, pinned).args
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("pinSessions(all=%v, %q) = %q, want %q", c.all, c.args, got, c.want)
		}
	}
	if got := pinSessions(options{args: []string{"lead"}}, nil).args; len(got) != 1 || got[0] != "lead" {
		t.Errorf("no pinned sessions: %q", got)
	}
}

// A backend that takes another transcript for a session argument still differs from the other one: the repeat
// resolves the argument on its own side and does not read the transcript the answer took.
func TestShadowShowsABackendThatTakesAnotherTranscript(t *testing.T) {
	prefix := dbOtherSession[:8]
	args := []string{"--role", "all", "--max", "0", prefix}
	t.Run("database answer", func(t *testing.T) {
		e, paths, unloaded := dbCorpus(t)
		// the database has no row of the other session and takes the main transcript for it
		ch := newFakeCH(t, []string{paths[0], paths[2], paths[3]}, unloaded)
		ch.files[0].session = dbOtherSession
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		rec := shadowAfterMove(t, e, srv.URL, backendDB, args, func() {})
		if rec.Diff == 0 && rec.Error == "" {
			t.Fatalf("the database read another transcript, the repeat shows no difference: %+v", rec)
		}
	})
	t.Run("files answer", func(t *testing.T) {
		e, paths, unloaded := dbCorpus(t)
		// the database takes the main transcript for the other session too
		ch := newFakeCH(t, paths, unloaded)
		ch.files[0].session = dbOtherSession
		srv := httptest.NewServer(ch)
		defer srv.Close()
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		rec := shadowAfterMove(t, e, srv.URL, backendFiles, args, func() {})
		if rec.Diff == 0 && rec.Error == "" {
			t.Fatalf("the database resolves the session to another transcript, the repeat shows no difference: %+v", rec)
		}
	})
}

// The input a session argument is pinned by: a live name by its session id, a full id by itself, an id prefix by
// the id of the transcript the answer found for it when that id starts with the prefix, a path not at all.
func TestSessionInput(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	nameLiveSession(t, e.home, "synthetic-live", dbOtherSession)
	main, other := paths[0], paths[1]
	cases := []struct{ arg, path, want string }{
		{"synthetic-live", main, dbOtherSession},
		{"id:synthetic-live", main, dbOtherSession},
		{sessionID[:6], main, sessionID},
		{"id:" + sessionID[:8], main, sessionID},
		{sessionID, other, sessionID},
		{paths[0], main, ""},
	}
	for _, c := range cases {
		if got, err := sessionInput(c.arg, e.home, c.path); got != c.want || err != nil {
			t.Errorf("sessionInput(%q, %q) = %q, %v; want %q", c.arg, c.path, got, err, c.want)
		}
	}
	// the answer read a transcript whose id does not start with the prefix: the prefix is not pinned
	a := &answer{}
	a.pin(dbOtherSession[:8], e.home, main)
	if len(a.sessions) != 0 || len(a.unpinned) != 1 || !strings.Contains(a.unpinned[0], "does not start") {
		t.Errorf("prefix of another id: sessions=%v unpinned=%q", a.sessions, a.unpinned)
	}
	// a registry record being written: the live name read is still pinned, another argument may be a live name too
	if err := os.WriteFile(filepath.Join(e.home, ".claude", "sessions", "1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := sessionInput("synthetic-live", e.home, main); got != dbOtherSession || err != nil {
		t.Errorf("live name with a broken record: %q, %v", got, err)
	}
	a = &answer{}
	a.pin(sessionID[:8], e.home, main)
	if len(a.sessions) != 0 || len(a.unpinned) != 1 {
		t.Errorf("prefix with a broken record: sessions=%v unpinned=%q", a.sessions, a.unpinned)
	}
}

// Why an argument stayed unpinned goes from the answer to the journal record of its repeat.
func TestShadowRecordsUnpinnedArguments(t *testing.T) {
	rec := shadowRepeat(shadowSpec{Args: []string{"--bad-flag"}, Unpinned: "x: live sessions read with error"}, t.TempDir())
	if rec.Unpinned != "x: live sessions read with error" {
		t.Fatalf("record %+v", rec)
	}
}

// An answer picked for the shadow lists no transcripts beyond what its own lookup does: on a large home such a
// listing takes seconds, and the agent waits for the answer.
func TestShadowPinListsNoTranscripts(t *testing.T) {
	const name = "synthetic-live"
	forms := []struct {
		name, arg string
		backend   string
		listings  int64 // the answer's own: the files list the names for an id prefix and for the link ids
	}{
		{"id prefix through db", dbOtherSession[:8], backendDB, 0},
		{"live name through db", name, backendDB, 0},
		{"full id through db", dbOtherSession, backendDB, 0},
		{"id prefix through files", dbOtherSession[:8], backendFiles, 2},
		{"live name through files", name, backendFiles, 1},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			e, paths, unloaded := dbCorpus(t)
			srv := httptest.NewServer(newFakeCH(t, paths, unloaded))
			defer srv.Close()
			t.Setenv("CLAUDE_CODE_SESSION_ID", "")
			nameLiveSession(t, e.home, name, dbOtherSession)
			var listings atomic.Int64
			old := transcriptPaths
			transcriptPaths = func(home string) ([]string, error) {
				listings.Add(1)
				return old(home)
			}
			t.Cleanup(func() { transcriptPaths = old })
			var answered int64
			rec := shadowAfterMove(t, e, srv.URL, form.backend, []string{"--role", "all", "--max", "0", form.arg},
				func() { answered = listings.Load() })
			if answered != form.listings {
				t.Errorf("the answer listed the transcripts %d times, want %d", answered, form.listings)
			}
			if rec.Error != "" || rec.Diff != 0 {
				t.Errorf("repeat %+v", rec)
			}
		})
	}
}

// The queued repeat starts in the slots: a transcript the call named by a relative path is read from the caller's
// folder, before the repeat parses the arguments.
func TestShadowChildReadsARelativePathFromTheCallersFolder(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	srv := httptest.NewServer(newFakeCH(t, paths, unloaded))
	defer srv.Close()
	t.Setenv("CLAUDE_CODE_SESSION_ID", dbOtherSession)
	t.Chdir(filepath.Dir(paths[1]))
	spec, code := shadowAnswer(t, e, srv.URL, backendDB, []string{"--role", "all", "--max", "0", filepath.Base(paths[1])})
	if code != 0 || len(spec.Keys) == 0 {
		t.Fatalf("primary code=%d keys=%d: the test compares nothing", code, len(spec.Keys))
	}
	dir := t.TempDir()
	spec.Slots, spec.Journal = filepath.Join(dir, "slots"), filepath.Join(dir, "journal.jsonl")
	mustDo(t, os.MkdirAll(spec.Slots, 0o700))
	specPath, err := writeSpec(spec)
	mustDo(t, err)
	t.Chdir(spec.Slots)
	t.Setenv("TL_SHADOW_SLOTS_HELD", "")
	mustDo(t, runShadowChild(specPath))
	data, err := os.ReadFile(spec.Journal)
	mustDo(t, err)
	var rec shadowRecord
	mustDo(t, json.Unmarshal(data, &rec))
	if rec.Error != "" || rec.Diff != 0 || rec.FilesKeys != len(spec.Keys) {
		t.Fatalf("repeat of a relative path from the slots: %+v, want the %d keys of the answer", rec, len(spec.Keys))
	}
}
