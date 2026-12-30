package main

import (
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

// plainGraft runs the command as it is, after the shell commands of before.
func (f *fixture) plainGraft(t *testing.T, before string) {
	t.Helper()
	f.graftScript(t, "while [ \"$1\" != -- ]; do shift; done\nshift\nexport GRAFT_ADMITTED=1\n"+before+"\nexec \"$@\"\n")
}

// waitFor is a shell command that says it has started and lasts until the test makes the file.
func waitFor(started, file string) string {
	return "touch " + started + "; i=0; until [ -e " + file + " ] || [ $i -gt 2000 ]; do sleep 0.01; i=$((i+1)); done"
}

func (f *fixture) touch(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

// Other work in the tree, a commit first of all, must never meet a mutant: not while mut waits in the queue, not while
// the tests run, not after a SIGKILL.
func TestTheTreeNeverHoldsTheMutant(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, "cp calc.go seen; "+waitFor("running", "finish")+"; "+sumsRight)
	f.plainGraft(t, waitFor("queued", "admitted"))
	cmd, _ := f.start(t, "a + b", "a - b", "calc.go", "--", "./...")
	waitForMarker(t, filepath.Join(f.dir, "queued"))
	f.unchanged(t)
	f.touch(t, "admitted")
	waitForMarker(t, filepath.Join(f.dir, "running"))
	f.unchanged(t)
	if seen, err := os.ReadFile(filepath.Join(f.dir, "seen")); err != nil || !strings.Contains(string(seen), "a - b") {
		t.Errorf("the tests saw %q, %v", seen, err)
	}
	if _, err := proc.StopChildGroup(cmd, 0, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	f.unchanged(t)
}

// A mutant shows in whatever way the tests read its file.
func TestFileReadWhileTheTestsRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `package calc
import ("os";"os/exec";"strings";"testing")
func has(t *testing.T, text, want string) { t.Helper(); if !strings.Contains(text, want) { t.Fatalf("no %q in %q", want, text) } }
func TestSource(t *testing.T) { b, _ := os.ReadFile("calc.go"); has(t, string(b), "(a, b int)") }
func TestData(t *testing.T) { b, _ := os.ReadFile("testdata/query.sql"); has(t, string(b), "id = 1") }
func TestScript(t *testing.T) { b, _ := exec.Command("./hello.sh").CombinedOutput(); has(t, string(b), "hello") }
`)
	if err := os.Mkdir(filepath.Join(f.dir, "testdata"), 0755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"testdata/query.sql": "WHERE id = 1\n", "hello.sh": "#!/bin/sh\necho hello\n"} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0755); err != nil {
			t.Fatal(err)
		}
	}
	block := func(file, old, new string) string {
		return file + "\n<<<<<<< SEARCH\n" + old + "\n=======\n" + new + "\n>>>>>>> REPLACE\n"
	}
	spec := block("calc.go", "(a, b int)", "(a int, b int)") + block("testdata/query.sql", "id = 1", "id = 2") + block("hello.sh", "hello", "bye")
	out, code := f.run(t, "-F", f.spec(t, spec), "--", "./...")
	for _, want := range []string{"calc.go:2 killed: FAIL TestSource", "testdata/query.sql:1 killed: FAIL TestData", "hello.sh:2 killed: FAIL TestScript"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("no %q in %d %q", want, code, out)
		}
	}
	f.unchanged(t)
}

// Tests that write into the file write into the copy. Tests that replace it cannot, with the mutant or without it.
func TestTestsThatChangeTheFile(t *testing.T) {
	t.Parallel()
	for check, want := range map[string]string{
		"echo '// more' >> calc.go; true":                  "survived: ",
		"cp calc.go new && mv new calc.go && " + sumsRight: "error: fails without the mutant: ",
	} {
		f := newFixture(t, goodTest)
		f.fakeGo(t, check)
		if out, _ := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); !strings.HasPrefix(out, want) {
			t.Errorf("%s: got %q, want %q", check, out, want)
		}
		f.unchanged(t)
	}
	// What the mount breaks shows only in a run with the same file mounted.
	f := newFixture(t, goodTest)
	f.fakeGo(t, "cp go.mod new && mv new go.mod && "+sumsRight)
	spec := "calc.go\n<<<<<<< SEARCH\na + b\n=======\na - b\n>>>>>>> REPLACE\ngo.mod\n<<<<<<< SEARCH\nfixture\n=======\nother\n>>>>>>> REPLACE\n"
	out, code := f.run(t, "-F", f.spec(t, spec), "--", "./...")
	if first, second, _ := strings.Cut(out, "\n"); code != 2 || !strings.HasPrefix(first, "calc.go:2 killed: ") || !strings.HasPrefix(second, "go.mod:1 error: fails without the mutant: ") {
		t.Errorf("got %d %q", code, out)
	}
}

// Git and editors replace a file, and the tests then read theirs.
func TestFileReplacedDuringTheRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, waitFor("started", "finish"))
	cmd, out := f.start(t, "a + b", "a - b", "calc.go", "--", "./...")
	waitForMarker(t, filepath.Join(f.dir, "started"))
	theirs := filepath.Join(f.dir, "theirs")
	if err := os.WriteFile(theirs, []byte("package calc\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(theirs, f.path); err != nil {
		t.Fatal(err)
	}
	f.touch(t, "finish")
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 2 || !strings.Contains(out.String(), "calc.go was replaced by another file during the run") {
		t.Errorf("got %d %q", code, out)
	}
	if now, err := os.ReadFile(f.path); err != nil || string(now) != "package calc\n" {
		t.Errorf("the file holds %q, %v", now, err)
	}
}

// Nothing is written to the file, so mut needs no right to.
func TestReadOnlyFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, sumsRight)
	if err := os.Chmod(f.path, 0444); err != nil {
		t.Fatal(err)
	}
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 0 || !strings.HasPrefix(out, "killed: ") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// Two muts in one tree run at once, and each sees its own mutant only.
func TestTwoMutsInOneTree(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, "if grep -q 'a - b' calc.go; then "+waitFor("started", "finish")+"; fi; "+sumsRight)
	cmd, first := f.start(t, "a + b", "a - b", "calc.go", "--", "./...")
	waitForMarker(t, filepath.Join(f.dir, "started"))
	if out, code := f.run(t, "a + b", "b + a", "calc.go", "--", "./..."); code != 1 || !strings.HasPrefix(out, "survived: ") {
		t.Errorf("the second mut: %d %q", code, out)
	}
	f.touch(t, "finish")
	if err := cmd.Wait(); err != nil || !strings.HasPrefix(first.String(), "killed: FAIL TestAdd") {
		t.Errorf("the first mut: %v %q", err, first)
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

// These runs say nothing of the mutant: the memory went to other work, someone stopped the tests.
func TestRunStoppedFromOutsideIsNotKilled(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){if Add(2,3)==5{panic(\"red\")}}\nfunc TestRed(t *testing.T){t.Fatal()}\n")
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 2 || !strings.HasPrefix(out, "error: fails without the mutant: ") {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

func TestEmptyOldIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := loadEdits(opts{positional: []string{"", "x", "calc.go"}}, nil); err == nil || err.Error() != "OLD is empty" {
		t.Errorf("got %v", err)
	}
}

// graft must not wait for mut to read a line that is too long for it.
func TestTooLongLineIsAnError(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
