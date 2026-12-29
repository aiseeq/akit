package edit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aiseeq/akit/v2/filelock"
)

func build(t *testing.T, edits ...Edit) *Plan {
	t.Helper()
	plan, err := Build(edits)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func one(file, old, repl string) Edit {
	return Edit{Files: []string{file}, Old: old, New: repl, Want: 1, Origin: "OLD"}
}

// A file named twice in one edit is searched once: its second name would search in the text already replaced.
func TestOneFileUnderTwoNamesInOneEdit(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"f": "foo\n", "g": "foo\n"}))
	if err := os.Symlink("f", "link"); err != nil {
		t.Fatal(err)
	}
	files := []string{"f", "link", "./f", "f", "g"}
	plan := build(t, Edit{Files: files, Old: "foo", New: "foobar", Want: 2})
	if !plan.OK() {
		t.Fatalf("mismatch: %q", plan.Mismatches())
	}
	if _, err := plan.Write(); err != nil || readFile(t, "f") != "foobar\n" || readFile(t, "g") != "foobar\n" {
		t.Errorf("%v: f %q, g %q", err, readFile(t, "f"), readFile(t, "g"))
	}
	if len(files) != 5 || files[1] != "link" {
		t.Errorf("the caller's list changed: %q", files)
	}
}

// The answer numbers lines of the text that is on the disk after it: the final one, or the old one of a refusal.
func TestLinesAreOfTheTextOnDisk(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"f": "a\nb\nc\nd  d\nc\n"}))
	if err := os.Symlink("f", "link"); err != nil {
		t.Fatal(err)
	}
	// b and c move down when a grows; the lines of b are cut out later
	plan := build(t, one("f", "b", "B1\nB2"), one("link", "a", "A1\nA2\nA3"), Edit{Files: []string{"f"}, Old: "c", New: "C", Want: 2}, one("f", "B1\nB2\n", ""))
	if got, want := plan.Summary(), "5 replacements in 1 file: f 5 (lines 1,4,4,4,6)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	grow := one("f", "a", "A1\nA2\nA3")
	for name, c := range map[string]struct {
		edit Edit
		want string
	}{
		"more than expected": {one("f", "c", "x\ny"), "expected 1, found 2 at f:3,5"},
		"near miss":          {one("f", "d d", "x"), "matches ignoring indentation/whitespace at f:4; closest text, f:4:\n    4\td  d"},
		"first line":         {one("f", "b\nz", "x"), `first line "b" found at f:2`},
		"typed escapes":      {one("f", `b\nc`, "x"), "1 match at f:2; type OLD and NEW exactly as in the file, best as a block in a heredoc (<<'EOF')"},
		"in the new text":    {one("f", "A3\nz", "x"), `first line "A3" found at f:1`},
	} {
		if m := build(t, grow, c.edit).Mismatches(); len(m) != 1 || !strings.HasSuffix(m[0], c.want) {
			t.Errorf("%s: %q, want %q", name, m, c.want)
		}
	}
}

// A place found exactly is not named again as a near miss when the text starts with a line break.
func TestNearMissIsNotTheExactPlace(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"f": "a\nb\nc\n  b\n"}))
	m := build(t, Edit{Files: []string{"f"}, Old: "\nb", New: "", Want: 2, Origin: "OLD"}).Mismatches()
	if want := "expected 2, found 1 at f:1; near-misses ignoring indentation/whitespace at f:4"; len(m) != 1 || !strings.HasSuffix(m[0], want) {
		t.Errorf("%q, want %q", m, want)
	}
}

func TestRefusalCutsALongLine(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"f": "a\n"}))
	m := build(t, one("f", strings.Repeat("ж", 50000), "")).Mismatches()
	if len(m) != 1 || len(m[0]) > 1000 || !strings.Contains(m[0], `ж"… (+49800)`) {
		t.Errorf("%d bytes: %.300q", len(m[0]), m)
	}
}

// A carriage return in some lines of a spec is text; in all of them it is how the spec itself ends lines, and then
// the file keeps its own line ends.
func TestCarriageReturnsOfASpec(t *testing.T) {
	const crlfText = "f\n<<<<<<< SEARCH\na\r\nb\r\n=======\nA\r\nB\r\r\nC\r\n>>>>>>> REPLACE\n"
	crlfSpec := strings.ReplaceAll("f\n<<<<<<< SEARCH\na\nb\n=======\nA\nB\n>>>>>>> REPLACE\n", "\n", "\r\n")
	for name, c := range map[string]struct{ file, spec, want string }{
		"in the text":              {"a\r\nb\r\nc\r\n", crlfText, "A\r\nB\r\r\nC\r\nc\r\n"},
		"in the spec":              {"a\nb\nc\n", crlfSpec, "A\nB\nc\n"},
		"in the spec and the file": {"a\r\nb\r\nc\r\n", crlfSpec, "A\r\nB\r\nc\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(writeFiles(t, map[string]string{"f": c.file}))
			edits, err := ParseSpec(strings.NewReader(c.spec))
			if err != nil {
				t.Fatal(err)
			}
			if got := string(edits[0].Apply([]byte(c.file))); got != c.want {
				t.Errorf("Apply: %q, want %q", got, c.want)
			}
			plan := build(t, edits...)
			if _, err := plan.Write(); err != nil || readFile(t, "f") != c.want {
				t.Errorf("%v: %q, want %q; %q", err, readFile(t, "f"), c.want, plan.Mismatches())
			}
		})
	}
}

// Text outside the blocks is an edit in another notation or the rest of the new text: skipping it would lose it.
func TestParseSpecTextOutsideBlocks(t *testing.T) {
	const block = "f\n<<<<<<< SEARCH\na\n=======\nb\n>>>>>>> REPLACE\n"
	for name, spec := range map[string]string{
		"another form after":  block + "FILE g\nOLD\nc\nNEW\nd\n",
		"another form before": "FILE g\nOLD\nc\nNEW\nd\n" + block,
		"the rest of a text":  block + "more\n",
	} {
		if edits, err := ParseSpec(strings.NewReader(spec)); err == nil || !strings.Contains(err.Error(), "outside a block") {
			t.Errorf("%s: %+v, %v", name, edits, err)
		}
	}
	if _, err := ParseSpecFor(strings.NewReader(block+"f\n"), "f"); err != nil {
		t.Errorf("the path of the FILE argument again: %v", err)
	}
}

// A write that keeps the size and the time of the file is still seen.
func TestWriteSeesASameLookingFile(t *testing.T) {
	dir := writeFiles(t, map[string]string{"f": "old"})
	path := filepath.Join(dir, "f")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, write := range map[string]func() error{
		"in place": func() error { return os.WriteFile(path, []byte("bob"), 0o640) },
		"replaced": func() error {
			if err := os.WriteFile(path+"2", []byte("bob"), 0o640); err != nil {
				return fmt.Errorf("write: %w", err)
			}
			return os.Rename(path+"2", path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte("old"), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
				t.Fatal(err)
			}
			plan := build(t, one(path, "old", "new"))
			time.Sleep(20 * time.Millisecond) // the clock of the file system moves in ticks
			if err := write(); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
				t.Fatal(err)
			}
			if _, err := plan.Write(); err == nil || readFile(t, path) != "bob" {
				t.Errorf("%v: %q", err, readFile(t, path))
			}
		})
	}
}

// A file closed for writing keeps its attributes too.
func TestWriteKeepsAttributesOfAReadOnlyFile(t *testing.T) {
	path := filepath.Join(writeFiles(t, map[string]string{"f": "old"}), "f")
	if err := unix.Setxattr(path, "user.test", []byte("value"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o440); err != nil {
		t.Fatal(err)
	}
	if _, err := build(t, one(path, "old", "new")).Write(); err != nil {
		t.Fatal(err)
	}
	value := make([]byte, 100)
	n, err := unix.Getxattr(path, "user.test", value)
	if err != nil || string(value[:n]) != "value" {
		t.Errorf("attribute %q, %v", value[:max(n, 0)], err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode() != 0o440 || readFile(t, path) != "new" {
		t.Errorf("%v, %v: %q", st, err, readFile(t, path))
	}
}

// A created file starts at its first line, however many there are.
func TestSummaryOfACreatedFile(t *testing.T) {
	t.Chdir(t.TempDir())
	plan := build(t, Edit{Files: []string{"new"}, New: "a\nb\nc\n", Want: 1, Create: true}, one("new", "b", "B\nB"))
	if got, want := plan.Summary(), "2 replacements in 1 file: new 2 (lines 1,2)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// lockDir locks a folder with a plain flock, as any other program does.
func lockDir(t *testing.T, dir string) (unlock func()) {
	t.Helper()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(d.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() { _ = d.Close() }
}

// Two edits of one folder go one after the other: the lock is on the folder of the file itself, not of a link to it.
func TestLockWaitsForAnotherEdit(t *testing.T) {
	dir := writeFiles(t, map[string]string{"f": "old"})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(dir, "f"), link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Join(dir, "f"), link, filepath.Join(dir, "new")} {
		release := lockDir(t, dir)
		done := make(chan error, 1)
		go func() {
			unlock, err := Lock([]Edit{one(name, "old", "new")})
			if err == nil {
				unlock()
			}
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("%s: locked beside another edit: %v", name, err)
		case <-time.After(50 * time.Millisecond):
		}
		release()
		if err := <-done; err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A folder that another program keeps locked is written without the lock.
func TestLockDoesNotWaitForever(t *testing.T) {
	dir := writeFiles(t, map[string]string{"f": "old"})
	defer lockDir(t, dir)()
	defer func(was time.Duration) { lockWait = was }(lockWait)
	lockWait = 10 * time.Millisecond
	e := one(filepath.Join(dir, "f"), "old", "new")
	unlock, err := Lock([]Edit{e})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := build(t, e).Write(); err != nil || readFile(t, e.Files[0]) != "new" {
		t.Errorf("%v: %q", err, readFile(t, e.Files[0]))
	}
}

// Where the file system has no locks the edit goes on without one; any other failure is told.
func TestLockThatFails(t *testing.T) {
	defer func() { lockFile = filelock.LockFile }()
	e := one(filepath.Join(t.TempDir(), "f"), "old", "new")
	for _, c := range []struct {
		err  error
		goes bool
	}{{unix.ENOTSUP, true}, {unix.ENOSYS, true}, {unix.ENOLCK, true}, {unix.EBADF, true}, {unix.EIO, false}} {
		lockFile = func(context.Context, *os.File, filelock.Mode) error { return fmt.Errorf("lock: %w", c.err) }
		unlock, err := Lock([]Edit{e})
		if c.goes && err != nil || !c.goes && !errors.Is(err, c.err) {
			t.Errorf("%v: got %v", c.err, err)
		}
		if err == nil {
			unlock()
		}
	}
}

func TestLockTakesEveryFolder(t *testing.T) {
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir()}
	var e Edit
	for _, dir := range dirs {
		e.Files = append(e.Files, filepath.Join(dir, "f"))
	}
	unlock, err := Lock([]Edit{e})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for i, dir := range dirs {
		d, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		// a plain flock: the lock is one that other programs meet
		if err := unix.Flock(int(d.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Errorf("folder %d is free: %v", i, err)
		}
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}
}

// Two edits that name the same folders in different order never wait for each other in a circle.
func TestLocksOfSeveralFoldersDoNotCross(t *testing.T) {
	x, y := filepath.Join(t.TempDir(), "f"), filepath.Join(t.TempDir(), "f")
	var wg sync.WaitGroup
	for _, files := range [][]string{{x, y}, {y, x}} {
		wg.Go(func() {
			for range 1000 {
				start := time.Now()
				unlock, err := Lock([]Edit{{Files: files}})
				if err != nil {
					t.Error(err)
					return
				}
				unlock()
				if time.Since(start) >= lockWait {
					t.Error("the locks were waited for in a circle")
					return
				}
			}
		})
	}
	wg.Wait()
}

// What cannot be locked is not a refusal, Build names a wrong path; one folder is locked once.
func TestLockOfOddPaths(t *testing.T) {
	dir := writeFiles(t, map[string]string{"f": "old", "g": "old"})
	names := []string{filepath.Join(dir, "none", "f"), filepath.Join(dir, "f"), filepath.Join(dir, "g"), dir + "/./f"}
	unlock, err := Lock([]Edit{{Files: names}})
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	lockDir(t, dir)() // free again
}

// When one of the files cannot be replaced, those before it get their old text back.
func TestWriteTakesBackWhatItReplaced(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"a": "old a", "b": "old b"}))
	before, err := os.Stat("a")
	if err != nil {
		t.Fatal(err)
	}
	create := func(name string) Edit { return Edit{Files: []string{name}, New: "mine", Want: 1, Create: true} }
	plan := build(t, one("a", "old", "new"), create("new"), one("b", "old", "new"), create("taken"))
	t.Cleanup(func() { beforeRename = func() {} })
	beforeRename = func() {
		if err := os.WriteFile("taken", []byte("of another"), 0o600); err != nil {
			t.Error(err)
		}
	}
	names, err := plan.Write()
	if err == nil || len(names) != 0 || !strings.Contains(err.Error(), "replace taken") || !strings.Contains(err.Error(), "nothing written") {
		t.Errorf("%q, %v", names, err)
	}
	got := map[string]string{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		got[e.Name()] = readFile(t, e.Name())
	}
	if len(got) != 3 || got["a"] != "old a" || got["b"] != "old b" || got["taken"] != "of another" {
		t.Errorf("left: %q", got)
	}
	if after, err := os.Stat("a"); err != nil || !os.SameFile(before, after) {
		t.Errorf("a is another file now: %v", err)
	}
}

// What another program wrote over a replaced file is not wiped by taking the file back, and the answer names the file.
func TestTakeBackLeavesWhatAnotherWrote(t *testing.T) {
	for name, foreign := range map[string]func() error{
		"in place": func() error { return os.WriteFile("a", []byte("bob"), 0o600) },
		"replaced": func() error {
			if err := os.WriteFile("other", []byte("bob"), 0o600); err != nil {
				return fmt.Errorf("write: %w", err)
			}
			return os.Rename("other", "a")
		},
	} {
		for _, exists := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, exists %v", name, exists), func(t *testing.T) {
				t.Chdir(writeFiles(t, map[string]string{"tmp": "new"}))
				if exists {
					if err := os.WriteFile("a", []byte("old"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				s := &swap{file: &file{path: "a", exists: exists}, tmp: "tmp", held: true}
				if err := s.put(false); err != nil {
					t.Fatal(err)
				}
				time.Sleep(20 * time.Millisecond) // the clock of the file system moves in ticks
				if err := foreign(); err != nil {
					t.Fatal(err)
				}
				left, err := failed([]*swap{s}, []string{"a"}, errors.New("replace b"), func(err error) error { return err })
				if !slices.Equal(left, []string{"a"}) || !strings.Contains(err.Error(), "take back a: another program changed it") || strings.Contains(err.Error(), "nothing written") {
					t.Errorf("%q, %v", left, err)
				}
				if got := readFile(t, "a"); got != "bob" {
					t.Errorf("a holds %q", got)
				}
			})
		}
	}
}

func TestSeveralFilesLeaveNoTemps(t *testing.T) {
	t.Chdir(writeFiles(t, map[string]string{"a": "old", "b": "old", "c": "old"}))
	plan := build(t, Edit{Files: []string{"a", "b", "c"}, Old: "old", New: "new", Want: 3})
	names, err := plan.Write()
	entries, rerr := os.ReadDir(".")
	if err != nil || rerr != nil || len(entries) != 3 || !slices.Equal(names, []string{"a", "b", "c"}) {
		t.Errorf("%q, %v; %v, %v", names, err, entries, rerr)
	}
}

// Check sees what Write would refuse: no temporary file can be made in a closed folder.
func TestCheckSeesAClosedDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a closed directory")
	}
	dir := writeFiles(t, map[string]string{"f": "old"})
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
	if err := build(t, one(filepath.Join(dir, "f"), "old", "new")).Check(); err == nil || !strings.Contains(err.Error(), "nothing written") {
		t.Errorf("check: %v", err)
	}
}
