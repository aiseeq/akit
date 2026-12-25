package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
)

// source replaces calc.go of the fixture.
func (f *fixture) source(t *testing.T, src string) {
	t.Helper()
	f.original = []byte(src)
	if err := os.WriteFile(f.path, f.original, 0644); err != nil {
		t.Fatal(err)
	}
	f.stamp(t)
}

// plainGraft runs the command as it is, after the shell commands of before.
func (f *fixture) plainGraft(t *testing.T, before string) {
	t.Helper()
	f.graftScript(t, "while [ \"$1\" != -- ]; do shift; done\nshift\nexport GRAFT_ADMITTED=1\n"+before+"\nexec \"$@\"\n")
}

// restoredSoon waits for the original bytes in the file.
func (f *fixture) restoredSoon(t *testing.T) {
	t.Helper()
	for range 200 {
		got, err := os.ReadFile(f.path)
		if err == nil && bytes.Equal(got, f.original) {
			time.Sleep(20 * time.Millisecond) // its time comes after the bytes
			f.unchanged(t)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, err := os.ReadFile(f.path)
	t.Fatalf("the mutant is still in the file: %q, %v", got, err)
}

// The file may hold the text of the mutant as its own. Restored by someone during the run, it stays as they left it.
func TestTextOfTheFileIsNotTakenForTheMutant(t *testing.T) {
	const src = "package calc\nfunc Add(a, b int) int { return a + b }\nfunc Sub(a, b int) int { return a - b }\n"
	for name, c := range map[string]struct{ check, want string }{
		"original put back":      {"cp calc.txt calc.go", src},
		"put back and edited":    {"{ cat calc.txt; echo '// theirs'; } > calc.go", src + "// theirs\n"},
		"edited beside a mutant": {"echo '// theirs' >> calc.go", src + "// theirs\n"},
	} {
		f := newFixture(t, goodTest)
		f.source(t, src)
		if err := os.WriteFile(filepath.Join(f.dir, "calc.txt"), []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
		f.fakeGo(t, c.check)
		out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
		if code != 2 || !strings.Contains(out, "calc.go changed during the run") {
			t.Errorf("%s: got %d %q", name, code, out)
		}
		if got, err := os.ReadFile(f.path); err != nil || string(got) != c.want {
			t.Errorf("%s: the file holds %q, want %q (%v)\n%s", name, got, c.want, err, out)
		}
	}
}

func TestRevert(t *testing.T) {
	const src = "one\ntwo\ntwo\nthree\n"
	for _, c := range []struct{ old, new, now, want string }{
		{"one", "two", "two\ntwo\ntwo\nthree\nfour\n", "one\ntwo\ntwo\nthree\nfour\n"},
		{"three", "two", "zero\none\ntwo\ntwo\ntwo\n", "zero\none\ntwo\ntwo\nthree\n"},
		{"one\n", "", "two\ntwo\nthree\nfour\n", "one\ntwo\ntwo\nthree\nfour\n"},
		{"one", "1", "zero\n1\ntwo\ntwo\nthree\nfour\n", "zero\none\ntwo\ntwo\nthree\nfour\n"}, // edits on both sides
		{"one", "two", "two\ntwo\nthree\n", ""},                                                // whose line is gone, the mutant or one of the file?
		{"one", "two", "zero\ntwo\ntwo\nthree\n", ""},                                          // both edited and removed
		{"one\n", "", "zero\ntwo\ntwo\nthree\n", ""},                                           // an edit in the very place of the deleted text
		{"one", "two", "two\nzero\ntwo\ntwo\ntwo\nthree\nfour\n", ""},                          // the same beside another edit
		{"one", "two", "two\ntwo\ntwo\ntwo\nthree\n", ""},                                      // a line equal to the mutant is new
	} {
		m := mutation{original: []byte(src), old: []byte(c.old), new: []byte(c.new)}
		m.changed = bytes.ReplaceAll(m.original, m.old, m.new)
		got, ok := m.revert([]byte(c.now))
		if ok != (c.want != "") || ok && string(got) != c.want {
			t.Errorf("%q for %q, then %q: got %q, %v; want %q", c.new, c.old, c.now, got, ok, c.want)
		}
	}
}

// A test of the mutant may delete the very tree: the answer still says where the original is.
func TestDeletedFileNamesItsCopy(t *testing.T) {
	f := newFixture(t, goodTest)
	f.fakeGo(t, "rm calc.go")
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	_, rest, told := strings.Cut(out, "calc.go is gone after the run, not restored (source copy: ")
	if code != 2 || !told {
		t.Fatalf("got %d %q", code, out)
	}
	if saved, err := os.ReadFile(strings.TrimSuffix(rest, ")")); err != nil || !bytes.Equal(saved, f.original) {
		t.Errorf("copy: %q, %v", saved, err)
	}
}

// A file mut may not write is no reason to leave the other mutants.
func TestReadOnlyFileIsAnErrorOfItsMutantOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only file")
	}
	f := newFixture(t, goodTest)
	f.fakeGo(t, "grep -q 'module fixture' go.mod")
	if err := os.Chmod(f.path, 0444); err != nil {
		t.Fatal(err)
	}
	spec := f.spec(t, "calc.go\n<<<<<<< SEARCH\na + b\n=======\na - b\n>>>>>>> REPLACE\ngo.mod\n<<<<<<< SEARCH\nfixture\n=======\nother\n>>>>>>> REPLACE\n")
	out, code := f.run(t, "-F", spec, "--", "./...")
	first, second, _ := strings.Cut(out, "\n")
	if code != 2 || !strings.HasPrefix(first, "calc.go:2 error: write calc.go: ") || strings.Contains(first, "restore") || !strings.HasPrefix(second, "go.mod:1 killed: ") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

func TestBrokenWrite(t *testing.T) {
	for _, c := range []struct {
		current, previous, next string
		want                    bool
	}{
		{"abXY", "abcd", "abXYZ", true},   // the file grows
		{"abXd", "abcd", "abXY", true},    // half of the new bytes
		{"aXcd", "abcd", "aX", true},      // written, not cut yet
		{"abXYZ1", "abcd", "abXY", false}, // more than either
		{"zbXd", "abcd", "abXY", false},
		{"ab", "abcd", "abXY", false}, // mut never leaves a file cut short
	} {
		if got := brokenWrite([]byte(c.current), []byte(c.previous), []byte(c.next)); got != c.want {
			t.Errorf("%q of %q over %q: %v", c.current, c.next, c.previous, got)
		}
	}
}

// SIGKILL leaves mut no time to restore the file: its keeper does.
func TestKilledMutRestoresTheFile(t *testing.T) {
	for _, local := range []bool{false, true} {
		f := newFixture(t, goodTest)
		f.fakeGo(t, "touch started; sleep 5")
		args := []string{"a + b", "a - b", "calc.go", "--", "./..."}
		if local { // graft kills the inner mut together with the tests or, as here, alone
			f.graftScript(t, "while [ \"$1\" != -- ]; do shift; done\nshift\ncase \"$1\" in go) exec \"$@\";; esac\n"+
				"\"$@\" & until [ -e started ]; do sleep 0.01; done; kill -9 $!; wait $!\n")
			args = append([]string{"--local"}, args...)
		}
		cmd, out := f.start(t, args...)
		waitForMarker(t, filepath.Join(f.dir, "started"))
		if !local {
			// The whole group, but not the keeper, which is in a session of its own.
			if _, err := proc.StopChild(cmd.Process.Pid, 20*time.Second, func() error {
				return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}); err != nil {
				t.Fatal(err)
			}
		}
		f.restoredSoon(t)
		_ = cmd.Wait()
		if local && !strings.Contains(out.String(), "the group run broke off, exit 137") {
			t.Errorf("got %q", out)
		}
	}
}

// graft has up to a minute to clean up after a signal, and mut may be killed before that.
func TestSignalRestoresTheFileAtOnce(t *testing.T) {
	f := newFixture(t, goodTest)
	f.graftScript(t, "trap '' TERM\ntouch started\ni=0; until [ -e finish ] || [ $i -gt 1000 ]; do sleep 0.01; i=$((i+1)); done\nexit 125\n")
	cmd, out := f.start(t, "a + b", "a - b", "calc.go", "--", "./...")
	waitForMarker(t, filepath.Join(f.dir, "started"))
	if err := proc.SignalCmd(cmd, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	f.restoredSoon(t)
	if err := os.WriteFile(filepath.Join(f.dir, "finish"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != exitTerminate || !strings.Contains(out.String(), "error: interrupted") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// kill -INT names mut alone, unlike Ctrl-C.
func TestInterruptOfMutAloneReachesGraft(t *testing.T) {
	f := newFixture(t, goodTest)
	f.graftScript(t, "trap 'exit 130' INT\ntouch started\nfor i in $(seq 2000); do sleep 0.01; done\n")
	cmd, _ := f.start(t, "a + b", "a - b", "calc.go", "--", "./...")
	waitForMarker(t, filepath.Join(f.dir, "started"))
	begun := time.Now()
	if err := proc.SignalCmd(cmd, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if code, took := cmd.ProcessState.ExitCode(), time.Since(begun); code != exitInterrupt || took > 10*time.Second {
		t.Errorf("exit %d after %v", code, took)
	}
	f.unchanged(t)
}

// Sent to the whole process group, a signal may end graft before mut gets it.
func TestSignalThatReachesGraftFirst(t *testing.T) {
	f := newFixture(t, goodTest)
	f.graftScript(t, "(sleep 0.05; kill -TERM $PPID) </dev/null >/dev/null 2>&1 &\nexit 143\n")
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != exitTerminate || !strings.HasPrefix(out, "error: interrupted") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// Two muts in one tree would run their tests on each other's mutants.
func TestMutsOfOneTreeTakeTurns(t *testing.T) {
	f := newFixture(t, goodTest)
	f.fakeGo(t, "touch started; sleep 0.3; "+sumsRight)
	other := filepath.Join(f.dir, "other.go")
	const src = "package calc\n\nconst unused = 1\n"
	if err := os.WriteFile(other, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	cmd, first := f.start(t, "a + b", "a - b", "calc.go", "--", "./...")
	waitForMarker(t, filepath.Join(f.dir, "started"))
	out, stderr, code := f.runWithEnv(t, nil, "unused = 1", "unused = 2", "other.go", "--", "./...")
	if code != 1 || !strings.HasPrefix(out, "survived: ") || !strings.Contains(stderr, "another mut works in ") {
		t.Errorf("the second mut: %d %q, stderr %q", code, out, stderr)
	}
	if err := cmd.Wait(); err != nil || !strings.HasPrefix(first.String(), "killed: FAIL TestAdd") {
		t.Errorf("the first mut: %v %q", err, first)
	}
	f.unchanged(t)
}

// Admitted by an outer graft, mut must not wait for one that may be waiting for this admission.
func TestAdmittedMutDoesNotWaitForAnother(t *testing.T) {
	f := newFixture(t, goodTest)
	f.plainGraft(t, "")
	dir, err := os.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	out, _, code := f.runWithEnv(t, []string{"GRAFT_ADMITTED=1"}, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 2 || !strings.HasPrefix(out, "error: another mut works in ") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// graft runs the tests once more here when they wrote files on the other machine; only that run counts.
func TestRunThatGraftRepeats(t *testing.T) {
	f := newFixture(t, goodTest)
	f.fakeGo(t, "true")
	f.plainGraft(t, `printf '{"Action":"start","Package":"fixture"}\n{"Action":"run","Package":"fixture","Test":"TestAdd"}\n{"Action":"fail","Package":"fixture","Test":"TestAdd"}\n{"Action":"fail","Package":"fixture"}\n{"Action":"start","Package":"fixture"}\n'
echo "graft: exec: pc exited 1 and wrote files there: out.txt, running here" >&2`)
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 1 || !strings.HasPrefix(out, "survived: ") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// These runs say nothing of the mutant: the memory went to other work, someone stopped the tests.
func TestRunStoppedFromOutsideIsNotKilled(t *testing.T) {
	failed := `printf '{"Action":"run","Package":"fixture","Test":"TestAdd"}\n{"Action":"fail","Package":"fixture","Test":"TestAdd"}\n{"Action":"fail","Package":"fixture"}\n'; `
	for script, want := range map[string]string{
		failed + "echo 'graft: the kernel killed 1 process(es) of heavy scope x during this step below its own ceiling 1G: at a memory limit above it or for lack of machine memory' >&2; exit 1": "error: the machine ran out of memory: the kernel killed 1 process",
		failed + "echo 'graft: stopped' >&2; exit 143": "error: the test run broke off, exit 143: graft: stopped; failed by then: TestAdd (fixture)",
	} {
		f := newFixture(t, goodTest)
		f.fakeGo(t, "true")
		f.plainGraft(t, "if grep -q 'a - b' calc.go; then "+script+"; fi")
		if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 2 || !strings.HasPrefix(out, want) {
			t.Errorf("got %d %q, want %q", code, out, want)
		}
		f.unchanged(t)
	}
}

// A test with a red subtest may have another one that the mutant fails.
func TestRedSubtestBesideTheOneThatTells(t *testing.T) {
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){\nt.Run(\"red\", func(t *testing.T){t.Fatal()})\nt.Run(\"sum\", func(t *testing.T){if Add(2,3)!=5{t.Fatal()}})\n}\n")
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 0 || !strings.HasPrefix(out, "killed: FAIL TestAdd (") {
		t.Errorf("got %d %q", code, out)
	}
	if out, code := f.run(t, "func Add", "// more\nfunc Add", "calc.go", "--", "./..."); code != 2 || !strings.HasPrefix(out, "error: fails without the mutant: ") {
		t.Errorf("a mutant no test tells: %d %q", code, out)
	}
	f.unchanged(t)
}

// Without the mutant a panic ends the package before TestRed: that it is red anyway is not known, so nothing is killed.
func TestRedTestHiddenByAPanic(t *testing.T) {
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){if Add(2,3)==5{panic(\"red\")}}\nfunc TestRed(t *testing.T){t.Fatal()}\n")
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 2 || !strings.HasPrefix(out, "error: fails without the mutant: ") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

func TestEmptyOldIsAnError(t *testing.T) {
	if _, err := loadEdits(opts{positional: []string{"", "x", "calc.go"}}, nil); err == nil || err.Error() != "OLD is empty" {
		t.Errorf("got %v", err)
	}
}

// graft must not wait for mut to read a line that is too long for it.
func TestTooLongLineIsAnError(t *testing.T) {
	f := newFixture(t, goodTest)
	f.graftScript(t, "head -c 17000000 /dev/zero | tr '\\0' x\necho\nhead -c 1000000 /dev/zero | tr '\\0' x\n")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, mutBinary, "a + b", "a - b", "calc.go", "--", "./...")
	cmd.Dir = f.dir
	cmd.Env = mutEnv(t, f.bin)
	cmd.WaitDelay = time.Second
	out, _ := cmd.Output()
	if code := cmd.ProcessState.ExitCode(); code != 2 || !strings.Contains(string(out), "token too long") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// The first line of a package that ended without a failed test may be go test's own.
func TestReasonOfAPackageWithoutAFailedTest(t *testing.T) {
	for output, want := range map[string]string{
		"exit status 3\n":   "killed: FAIL x: exit status 3",
		"FAIL\tx\t0.020s\n": "killed: FAIL x: test process failed, last started TestA",
	} {
		events := []event{
			{Action: "run", Package: "x", Test: "TestA"},
			{Action: "output", Package: "x", Test: "TestA", Output: "=== RUN   TestA\n"},
			{Action: "output", Package: "x", Output: output},
			{Action: "fail", Package: "x"},
		}
		if v := classify(events, "", 1); v.Text != want {
			t.Errorf("got %q, want %q", v.Text, want)
		}
	}
}
