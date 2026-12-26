package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// heldSet is a restorer over files given as content, the first path the transcript.
func heldSet(t *testing.T, e env, to string, paths []string, content map[string]string) *restorer {
	t.Helper()
	file := func(p string) restoreFile {
		return restoreFile{path: p, open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content[p])), nil }}
	}
	r := &restorer{ctx: t.Context(), e: e, to: to, main: file(paths[0])}
	for _, p := range paths[1:] {
		r.files = append(r.files, file(p))
	}
	return r
}

// tree is every file below dir with its content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		out[p] = string(data)
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return out
}

func putFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func restoreCase(t *testing.T) (e env, root string, paths []string, content map[string]string) {
	t.Helper()
	e = env{home: t.TempDir(), now: time.Now()}
	root = filepath.Join(e.home, ".claude", "projects")
	session := filepath.Join(root, "-p", "50000000-0000-4000-8000-000000000001")
	content = map[string]string{
		session + ".jsonl": "{}\n{}\n",
		filepath.Join(session, "subagents", "agent-a.jsonl"):      "{}\n",
		filepath.Join(session, "subagents", "agent-a.meta.json"):  "{\"a\":1}",
		filepath.Join(session, "tool-results", "b1.txt"):          "one\x00\xff",
		filepath.Join(session, "tool-results", "zz-the-last.txt"): "",
	}
	paths = slices.Sorted(maps.Keys(content))
	i := slices.Index(paths, session+".jsonl")
	paths = append([]string{paths[i]}, slices.Delete(slices.Clone(paths), i, i+1)...)
	return e, root, paths, content
}

func TestRestoreWritesAll(t *testing.T) {
	e, root, paths, content := restoreCase(t)
	var out bytes.Buffer
	// a tool result is in place already, old: it stays and gets the time of now
	old := time.Now().AddDate(0, 0, -20)
	putFile(t, paths[3], content[paths[3]])
	if err := os.Chtimes(paths[3], old, old); err != nil {
		t.Fatal(err)
	}
	if err := heldSet(t, e, "", paths, content).restore(&out); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, root); !maps.Equal(got, content) {
		t.Fatalf("restored %q, want %q", got, content)
	}
	for _, p := range paths {
		if st, err := os.Stat(p); err != nil || time.Since(st.ModTime()) > time.Minute {
			t.Errorf("%s: time %v, error %v", p, st.ModTime(), err)
		}
	}
	if want := "restored 5 files, 21 bytes: " + paths[0] + "\n"; out.String() != want {
		t.Errorf("printed %q, want %q", out.String(), want)
	}
}

func TestRestoreToFolder(t *testing.T) {
	e, root, paths, content := restoreCase(t)
	for _, p := range paths {
		putFile(t, p, "live "+content[p]) // the files in place do not matter
	}
	before, to := tree(t, root), t.TempDir()
	if err := heldSet(t, e, to, paths, content).restore(io.Discard); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for p, data := range content {
		rel, err := filepath.Rel(e.home, p)
		if err != nil {
			t.Fatal(err)
		}
		want[filepath.Join(to, rel)] = data
	}
	if got := tree(t, to); !maps.Equal(got, want) {
		t.Fatalf("restored %q, want %q", got, want)
	}
	if !maps.Equal(tree(t, root), before) {
		t.Fatal("the files in place changed")
	}
}

// What is on disk stays as it was, and nothing is added beside it.
func TestRestoreRefuses(t *testing.T) {
	cut := errors.New("cut")
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, r *restorer, paths []string)
		want  string
	}{
		{"transcript in place", func(t *testing.T, _ *restorer, paths []string) { putFile(t, paths[0], "{}\n{}\n") }, "is there already"},
		{"transcript is a dead link", func(t *testing.T, _ *restorer, paths []string) {
			if err := os.MkdirAll(filepath.Dir(paths[0]), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/nowhere/x", paths[0]); err != nil {
				t.Fatal(err)
			}
		}, "is there already"},
		{"other content", func(t *testing.T, _ *restorer, paths []string) { putFile(t, paths[4], "mine") }, "with other content"},
		{"a file does not read", func(_ *testing.T, r *restorer, _ []string) {
			r.files[2].open = func() (io.ReadCloser, error) { return nil, cut }
		}, "cut"},
		{"a name taken meanwhile", func(t *testing.T, r *restorer, paths []string) {
			putOld(t, paths[2], "{\"a\":1}") // in place already: keeps its time
			open := r.main.open              // the transcript is read last, after the others were compared
			r.main.open = func() (io.ReadCloser, error) {
				putFile(t, paths[4], "mine")
				return open()
			}
		}, "put in place"},
		{"stopped before the files are placed", func(_ *testing.T, r *restorer, _ []string) {
			ctx, stop := context.WithCancel(r.ctx)
			r.ctx = ctx
			open := r.main.open
			r.main.open = func() (io.ReadCloser, error) { stop(); return open() }
		}, "stopped, nothing is written"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, root, paths, content := restoreCase(t)
			r := heldSet(t, e, "", paths, content)
			c.setup(t, r, paths)
			before := treeNames(t, root)
			err := r.restore(io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
			if c.name == "a name taken meanwhile" {
				before = slices.Sorted(slices.Values(append(before, filepath.Dir(paths[4])+"/", paths[4]+"=mine")))
				if st, err := os.Stat(paths[2]); err != nil || time.Since(st.ModTime()) < time.Hour {
					t.Errorf("a refusal changed the time of a file in place: %v, error %v", st.ModTime(), err)
				}
			}
			if after := treeNames(t, root); !slices.Equal(before, after) {
				t.Fatalf("files before %q, after %q", before, after)
			}
		})
	}
}

func putOld(t *testing.T, path, data string) {
	t.Helper()
	putFile(t, path, data)
	old := time.Now().AddDate(0, 0, -20)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

// treeNames is what is below dir: a file as "path=content", a link as its target, a folder as "path/".
func treeNames(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			out = append(out, p+"/")
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			out = append(out, p+"->"+target)
			return err
		}
		data, err := os.ReadFile(p)
		out = append(out, p+"="+string(data))
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestRestoreArgs(t *testing.T) {
	for _, c := range []struct {
		args string
		want restoreOptions
		err  string
	}{
		{"abc", restoreOptions{id: "abc"}, ""},
		{"--to d abc", restoreOptions{id: "abc", to: "d"}, ""},
		{"abc --to=d", restoreOptions{id: "abc", to: "d"}, ""},
		{"abc --list", restoreOptions{id: "abc", list: true}, ""},
		{"", restoreOptions{}, "needs a SESSION"},
		{"--list", restoreOptions{}, "needs a SESSION"},
		{"abc def", restoreOptions{}, "one SESSION"},
		{"abc --to", restoreOptions{}, "needs a folder"},
		{"abc --to=", restoreOptions{}, "needs a folder"},
		{"abc --list --to d", restoreOptions{}, "writes nothing"},
		{"abc --force", restoreOptions{}, "unknown flag --force"},
	} {
		got, err := parseRestoreArgs(strings.Fields(c.args))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: error %v, want %q", c.args, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q: %+v %v, want %+v", c.args, got, err, c.want)
		}
	}
}

// The whole way against a live server: the loader stores a session, a subagent and a rollout; they go from disk and
// come back byte for byte; the loader then knows them again and loads no line twice.
func TestLiveRestore(t *testing.T) {
	if os.Getenv("AKIT_CLICKHOUSE_TEST") != "1" {
		t.Skip("set AKIT_CLICKHOUSE_TEST=1 to run against a local ClickHouse server")
	}
	base := cmp.Or(os.Getenv("AKIT_CLICKHOUSE_URL"), "http://127.0.0.1:18123")
	e := fakeHome(t)
	const id = "90000000-0000-4000-8000-000000000777"
	session := filepath.Join(e.home, ".claude", "projects", "-home-x-restore", id)
	rollout := filepath.Join(e.home, ".local", "state", "worker", "job1", "codex", "sessions", "2026", "10", "25",
		"rollout-2026-10-25T10-47-55-01a172ac-0000-7000-8000-000000000001.jsonl")
	at := time.Now().UTC().Add(-time.Hour)
	sub := filepath.Join(session, "subagents", "agent-a1b2c3d4e5f60718.jsonl")
	writeWorkFile(t, session+".jsonl", []string{workRecord(t, "user", at, "FIRST", ""), workRecord(t, "user", at.Add(time.Minute), "SECOND", "")})
	writeWorkFile(t, sub, []string{workRecord(t, "user", at, "BRIEF", "")})
	putFile(t, strings.TrimSuffix(sub, ".jsonl")+".meta.json", `{"agentType":"general-purpose","description":"d"}`)
	large := make([]byte, 20<<20)
	src := rand.NewChaCha8([32]byte{1})
	if _, err := src.Read(large); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(session, "tool-results", "large.txt"), string(large))
	putFile(t, filepath.Join(session, "tool-results", "b1.txt"), "a\tb\\n\x00\xff\n")
	putFile(t, filepath.Join(session, "tool-results", "empty.txt"), "")
	putFile(t, rollout, `{"timestamp":"`+at.Format(time.RFC3339Nano)+`","type":"session_meta","payload":{"id":"01a172ac-0000-7000-8000-000000000001","cwd":"/x"}}`+"\n")
	external := filepath.Join(e.home, ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-47-56-01a172ad-0000-7000-8000-000000000002.jsonl")
	putFile(t, external, `{"timestamp":"`+at.Format(time.RFC3339Nano)+`","type":"session_meta","payload":{"id":"01a172ad-0000-7000-8000-000000000002","cwd":"/y"}}`+"\n")

	bin := dbtest.BuildTlfeed(t)
	db := fmt.Sprintf("tl_test_%08x", rand.Uint32())
	t.Cleanup(func() { liveQuery(t, base, "DROP DATABASE IF EXISTS "+db+" SYNC") })
	run := t.TempDir()
	feed := func() {
		t.Helper()
		cmd := exec.Command(bin, "--once", "--url", base, "--db", db, "--home", e.home, "--state", "")
		cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+run, "XDG_STATE_HOME="+run)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tlfeed: %v\n%s", err, out)
		}
	}
	held := func() string {
		t.Helper()
		var out []string
		for _, q := range []string{"SELECT groupArray((file_id, path, lines, ingested)) FROM (SELECT * FROM " + db + ".files FINAL ORDER BY path)",
			"SELECT count(), uniqExact(file_id, line) FROM " + db + ".raw", "SELECT count() FROM " + db + ".events",
			"SELECT count() FROM " + db + ".usage_log", "SELECT count() FROM " + db + ".blobs FINAL"} {
			out = append(out, liveQuery(t, base, q))
		}
		return strings.Join(out, "\n")
	}
	feed()
	putFile(t, filepath.Join(session, "tool-results", "b1.txt"), "the second version\n")
	feed()
	before := held()
	t.Setenv("TL_CLICKHOUSE_URL", base)
	t.Setenv("TL_CLICKHOUSE_DB", db)
	e.connect = nil
	tl := func(want int, args ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if code := restoreMain(args, e, &out, &errs); code != want {
			t.Fatalf("tl restore %q: code %d, want %d: %s", args, code, want, errs.String())
		}
		return out.String() + errs.String()
	}
	root := filepath.Join(e.home, ".claude", "projects", "-home-x-restore")
	files, fighter, outside := tree(t, root), tree(t, filepath.Dir(rollout)), tree(t, filepath.Dir(external))
	if msg := tl(exitRead, id); !strings.Contains(msg, "is there already") {
		t.Fatalf("over a live transcript: %s", msg)
	}
	list := strings.Split(strings.TrimSpace(tl(0, id, "--list")), "\n")
	if len(list) != len(files) || !strings.HasPrefix(list[0], session+".jsonl\t") {
		t.Fatalf("list of %d files: %q", len(files), list)
	}
	if line := tl(0, "01a172ad-0000-7000-8000-000000000002", "--list"); !strings.HasPrefix(line, external+"\t") || strings.Count(line, "\n") != 1 {
		t.Fatalf("list of a rollout outside worker tasks: %q", line)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{rollout, external} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	feed() // the loader sees them gone
	tl(0, sub)
	if got := tree(t, root); len(got) != 2 || got[sub] != files[sub] {
		t.Fatalf("a subagent alone: %d files", len(got))
	}
	tl(0, id[:8])
	if got := tree(t, root); !maps.Equal(got, files) {
		t.Fatalf("restored %q, want %q", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(files)))
	}
	tl(0, "01a172ac-0000-7000-8000-000000000001")
	if got := tree(t, filepath.Dir(rollout)); !maps.Equal(got, fighter) {
		t.Fatal("the rollout came back different")
	}
	tl(0, "01a172ad-0000-7000-8000-000000000002")
	if got := tree(t, filepath.Dir(external)); !maps.Equal(got, outside) {
		t.Fatal("the rollout outside worker tasks came back different")
	}
	feed()
	if after := held(); after != before {
		t.Fatalf("the tables before:\n%s\nafter the files came back:\n%s", before, after)
	}
	tl(exitUsage, "90000000-0000-4000-8000-000000000778")
}

// lockPoll is enough for a restore that waits to look at the lock.
const lockPoll = 50 * time.Millisecond

// A second restore of the session waits for the first: it must not take the files placed by then for its own.
func TestRestoreWaitsForAnother(t *testing.T) {
	e, root, paths, content := restoreCase(t)
	first, second := heldSet(t, e, "", paths, content), heldSet(t, e, "", paths, content)
	reading, goOn := make(chan struct{}), make(chan struct{})
	open := first.main.open
	first.main.open = func() (io.ReadCloser, error) {
		close(reading)
		<-goOn
		return open()
	}
	done := make(chan error, 2)
	go func() { done <- first.restore(io.Discard) }()
	<-reading

	for _, set := range [][]string{paths, paths[1:2]} { // a subagent of the session goes to another folder
		short, cancel := context.WithTimeout(t.Context(), 3*lockPoll)
		stopped := heldSet(t, e, "", set, content)
		stopped.ctx = short
		err := stopped.restore(io.Discard)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "another restore") {
			t.Fatalf("a restore of %s beside another ended with %v", set[0], err)
		}
	}
	opened := make(chan struct{}, 1)
	second.files[0].open = func() (io.ReadCloser, error) {
		opened <- struct{}{}
		return nil, errors.New("read while another restore runs")
	}
	go func() { done <- second.restore(io.Discard) }()
	close(goOn)
	var failed []string
	for range 2 {
		if err := <-done; err != nil {
			failed = append(failed, err.Error())
		}
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "is there already") || len(opened) != 0 {
		t.Fatalf("errors %q", failed)
	}
	if got := tree(t, root); !maps.Equal(got, content) {
		t.Fatalf("files %q, want %q", got, content)
	}
}

// One folder has two names: a restore by one waits for a restore by the other, whose files aside it would remove.
func TestRestoreWaitsUnderAnotherName(t *testing.T) {
	e, root, paths, content := restoreCase(t)
	other := t.TempDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(e.home, ".claude"), filepath.Join(other, ".claude")); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(filepath.Dir(paths[0]), "50000000-0000-4000-8000-000000000002.jsonl")
	content[next] = "{}\n"
	first := heldSet(t, e, "", paths, content)
	reading, goOn := make(chan struct{}), make(chan struct{})
	open := first.main.open
	first.main.open = func() (io.ReadCloser, error) {
		close(reading)
		<-goOn
		return open()
	}
	done := make(chan error, 1)
	go func() { done <- first.restore(io.Discard) }()
	<-reading
	short, cancel := context.WithTimeout(t.Context(), 3*lockPoll)
	defer cancel()
	second := heldSet(t, e, other, []string{next}, content)
	second.ctx = short
	if err := second.restore(io.Discard); err == nil || !strings.Contains(err.Error(), "another restore") {
		t.Errorf("a restore beside another ended with %v", err)
	}
	close(goOn)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	second.ctx = t.Context()
	if err := second.restore(io.Discard); err != nil {
		t.Fatal(err)
	}
	again := heldSet(t, e, other, paths, content)
	if err := again.restore(io.Discard); err == nil || !strings.Contains(err.Error(), "is there already") {
		t.Errorf("the same session by another name ended with %v", err)
	}
	if got := tree(t, root); !maps.Equal(got, content) {
		t.Fatalf("files %q, want %q", got, content)
	}
}

// A restore waits for another that fails and takes back the folder they both go to: the folder is made again.
func TestRestoreAfterFolderIsTakenBack(t *testing.T) {
	e, root, paths, content := restoreCase(t)
	other := t.TempDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(e.home, ".claude"), filepath.Join(other, ".claude")); err != nil {
		t.Fatal(err)
	}
	first := heldSet(t, e, "", paths, content)
	reading, goOn := make(chan struct{}), make(chan struct{})
	first.main.open = func() (io.ReadCloser, error) {
		close(reading)
		<-goOn
		return nil, errors.New("no answer")
	}
	failed, done := make(chan error, 1), make(chan error, 1)
	go func() { failed <- first.restore(io.Discard) }()
	<-reading
	go func() { done <- heldSet(t, e, other, paths, content).restore(io.Discard) }()
	<-time.After(2 * lockPoll) // the second has the folder open by now
	close(goOn)
	if err := <-failed; err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("the first ended with %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := tree(t, root); !maps.Equal(got, content) {
		t.Fatalf("files %q, want %q", got, content)
	}
}

// A folder taken back and made again by somebody else while its lock was waited for: the lock is of the new one.
func TestFolderLockIsOfTheFolderThere(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "p")
	var made folders
	var first, second folderLocks
	if err := first.add(t.Context(), dir, &made); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		var made folders
		done <- second.add(t.Context(), dir, &made)
	}()
	<-time.After(2 * lockPoll) // the second has the folder open by now
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	first.release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	defer second.release()
	there, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer there.Close()
	if !second.holds(there) {
		t.Error("the lock is of the folder that is gone")
	}
}

// A tl of an earlier version locks the folder itself with a plain flock: each of the two waits for the other, and no
// lock file appears among the transcripts.
func TestFolderLockIsThatOfEarlierVersions(t *testing.T) {
	dir := t.TempDir()
	earlier, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer earlier.Close()
	if err := syscall.Flock(int(earlier.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	var made folders
	var locks folderLocks
	short, cancel := context.WithTimeout(t.Context(), lockPoll)
	defer cancel()
	if err := locks.add(short, dir, &made); err == nil || !strings.Contains(err.Error(), "another restore") {
		t.Fatalf("a lock beside an earlier version: %v", err)
	}
	if err := syscall.Flock(int(earlier.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := locks.add(t.Context(), dir, &made); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(earlier.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("an earlier version beside this one: %v", err)
	}
	locks.release()
	if err := syscall.Flock(int(earlier.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("an earlier version after the release: %v", err)
	}
	if entries, err := os.ReadDir(dir); len(entries) != 0 || err != nil {
		t.Errorf("the lock left %v, %v", entries, err)
	}
}

// A restore stopped while it waits leaves the folder it has made: another has the lock of it and works there.
func TestFolderLockStoppedLeavesTheFolder(t *testing.T) {
	top := t.TempDir()
	var made folders
	var first folderLocks
	if err := first.add(t.Context(), filepath.Join(top, "p"), &made); err != nil {
		t.Fatal(err)
	}
	defer first.release()
	// by this name the folder is not there until "new" is made: the second makes it and finds it locked
	dir := top + "/new/../p"
	ctx, cancel := context.WithTimeout(t.Context(), lockPoll)
	defer cancel()
	late := folders{made: []string{"before"}}
	var second folderLocks
	if err := second.add(ctx, dir, &late); err == nil || !strings.Contains(err.Error(), "another restore") {
		t.Fatalf("ended with %v", err)
	}
	if !slices.Equal(late.made, []string{"before"}) {
		t.Errorf("to take back: %q", late.made)
	}
}

// A symlink to a folder that is not there, a disk not mounted, is somebody's: a failed restore does not remove it.
func TestRestoreLeavesDanglingLink(t *testing.T) {
	e, _, paths, content := restoreCase(t)
	link, target := filepath.Join(e.home, ".claude"), filepath.Join(t.TempDir(), "away")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := heldSet(t, e, "", paths, content).restore(io.Discard); err == nil {
		t.Error("restored below a link that leads nowhere")
	}
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Errorf("the link is %q, %v", got, err)
	}
}

// A transcript right in the root: its folder is locked already, the restore does not wait for itself.
func TestRestoreIntoTheRoot(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "a.jsonl")
	content := map[string]string{path: "{}\n"}
	r := heldSet(t, env{home: home, now: time.Now()}, "", []string{path}, content)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r.ctx = ctx
	if err := r.restore(io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := tree(t, home); !maps.Equal(got, content) {
		t.Fatalf("files %q, want %q", got, content)
	}
}

// What somebody else has put under the name of a placed file since is not taken back.
func TestTakeBackLeavesForeign(t *testing.T) {
	dir := t.TempDir()
	var linked []staged
	for _, name := range []string{"ours", "foreign", "gone"} {
		s := staged{dest: filepath.Join(dir, name), tmp: filepath.Join(dir, name+".tmp")}
		putFile(t, s.tmp, "x")
		if err := os.Link(s.tmp, s.dest); err != nil {
			t.Fatal(err)
		}
		linked = append(linked, s)
	}
	for _, s := range linked[1:] {
		if err := os.Remove(s.dest); err != nil {
			t.Fatal(err)
		}
	}
	putFile(t, linked[1].dest, "x")
	if err := takeBack(linked); err != nil {
		t.Fatal(err)
	}
	want := []string{"foreign", "foreign.tmp", "gone.tmp", "ours.tmp"}
	var got []string
	for p := range tree(t, dir) {
		got = append(got, filepath.Base(p))
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Fatalf("left %q, want %q", got, want)
	}
}

func TestNewestByPath(t *testing.T) {
	rows := []transcriptdb.File{{Path: "a", ID: 1, LoadedMS: 5}, {Path: "a", ID: 2, LoadedMS: 9}, {Path: "a", ID: 3, LoadedMS: 7}, {Path: "b", ID: 4}}
	got := newestByPath(rows)
	if len(got) != 2 || got["a"].ID != 2 || got["b"].ID != 4 {
		t.Fatalf("%+v", got)
	}
}

// A database that does not answer is not a session that does not exist: a caller that cleans up tells them apart.
func TestRestoreExitCodes(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	const id = "90000000-0000-4000-8000-000000000778"
	e.serve(t, newFakeCH(t, nil, nil))
	var errs bytes.Buffer
	if code := restoreMain([]string{id, "--list"}, e, io.Discard, &errs); code != exitUsage {
		t.Errorf("no such session: code %d, want %d: %s", code, exitUsage, errs.String())
	}
	e.connect = noDatabase
	errs.Reset()
	if code := restoreMain([]string{id, "--list"}, e, io.Discard, &errs); code != exitRead {
		t.Errorf("no database: code %d, want %d: %s", code, exitRead, errs.String())
	}
}

// A Codex rollout outside worker tasks is found by its id too, after the sessions: it cannot be taken for one of them.
func TestRestoreFindsExternalRollout(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	at := time.Now().UTC().Add(-time.Hour)
	rollout := func(id string) string {
		p := filepath.Join(e.home, ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-47-55-"+id+".jsonl")
		putFile(t, p, `{"timestamp":"`+at.Format(time.RFC3339Nano)+`","type":"session_meta","payload":{"id":"`+id+`","cwd":"/x"}}`+"\n")
		return p
	}
	const ext, shared = "01a172ac-0000-7000-8000-000000000002", "90000000-0000-7000-8000-000000000003"
	const id = "90000000-0000-4000-8000-000000000780"
	session := filepath.Join(e.home, ".claude", "projects", "-p", id+".jsonl")
	writeWorkFile(t, session, []string{workRecord(t, "user", at, "FIRST", "")})
	alone, beside := rollout(ext), rollout(shared)
	e.serve(t, newFakeCH(t, []string{session, alone, beside}, nil))
	c, err := e.client()
	if err != nil {
		t.Fatal(err)
	}
	r := &restorer{c: c, ctx: t.Context(), e: e}
	for arg, want := range map[string]string{
		ext: alone, "id:" + ext: alone, ext[:8]: alone, alone: alone, shared: beside,
		id: session, id[:8]: session, session: session,
		id + ":3": session, "id:" + id + ":3": session, session + ":3": session, ext + ":3": alone, alone + ":3": alone,
	} {
		if got, err := r.transcriptPath(t.Context(), arg); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", arg, got, err, want)
		}
	}
	if got, err := r.transcriptPath(t.Context(), "deadbeef"); err == nil || failureCode(err) != exitUsage {
		t.Errorf("an unknown id: %q, %v", got, err)
	}
}

// A transcript loaded in part is a failure to wait out, not a session that does not exist.
func TestRestoreLoadedInPart(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	const id = "90000000-0000-4000-8000-000000000779"
	path := filepath.Join(e.home, ".claude", "projects", "-p", id+".jsonl")
	line := `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"hello"}}` + "\n"
	putFile(t, path, line+line)
	ch := newFakeCH(t, []string{path}, nil)
	e.serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if strings.Contains(r.URL.Query().Get("query")+string(body), "FORMAT JSONEachRow") {
			fmt.Fprintf(w, `{"file_id":1,"path":%q,"kind":"claude","size":%d,"ingested":%d,"lines":1}`+"\n", path, 2*len(line), len(line))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		ch.ServeHTTP(w, r)
	}))
	var errs bytes.Buffer
	if code := restoreMain([]string{id, "--list"}, e, io.Discard, &errs); code != exitRead || !strings.Contains(errs.String(), "loaded in part") {
		t.Errorf("code %d, want %d: %s", code, exitRead, errs.String())
	}
}

// Folders made for a file that could not be put in place are taken back.
func TestPlaceRemembersFolders(t *testing.T) {
	dir := t.TempDir()
	var made folders
	if err := place([]staged{{dest: filepath.Join(dir, "a", "b", "f"), tmp: filepath.Join(dir, "missing")}}, &made); err == nil {
		t.Fatal("a missing file is placed")
	}
	made.remove()
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("left %v, %v", left, err)
	}
}

// What a killed restore has left is removed by the next one in the folder; a file of that name is not ours.
func TestRestoreRemovesLeftAside(t *testing.T) {
	e, root, paths, content := restoreCase(t)
	dir := filepath.Dir(paths[0])
	putFile(t, filepath.Join(dir, asidePrefix+"1", "0"), "left")
	file := filepath.Join(dir, asidePrefix+"file")
	putFile(t, file, "kept")
	if err := heldSet(t, e, "", paths, content).restore(io.Discard); err != nil {
		t.Fatal(err)
	}
	content[file] = "kept"
	if got := tree(t, root); !maps.Equal(got, content) {
		t.Fatalf("files %q, want %q", got, content)
	}
}

// A closed terminal stops restore as Ctrl-C does: with an exit code of its own, not killed by the signal.
func TestRestoreHangup(t *testing.T) {
	const id = "90000000-0000-4000-8000-000000000780"
	if home := os.Getenv("TL_RESTORE_HANGUP_HOME"); home != "" {
		os.Exit(restoreMain([]string{id, "--list"}, env{home: home, now: time.Now()}, io.Discard, os.Stderr))
	}
	asked := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the end of the connection is seen after the body
		select {
		case asked <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRestoreHangup$")
	cmd.Env = append(os.Environ(), "TL_RESTORE_HANGUP_HOME="+t.TempDir(), "TL_CLICKHOUSE_URL="+srv.URL)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case <-asked:
	case err := <-ended:
		t.Fatalf("ended before the signal: %v: %s", err, errs.String())
	}
	if err := proc.SignalChild(cmd.Process.Pid, syscall.SIGHUP); err != nil {
		t.Error(err)
	}
	if err := <-ended; cmd.ProcessState.ExitCode() != exitRead {
		t.Fatalf("ended with %v, want code %d: %s", err, exitRead, errs.String())
	}
}
