package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
)

// mutBinary is the test binary itself: with mutAsMain set it runs mut's main
// instead of the tests, so no separate build and no build directory to clean.
var mutBinary string

const mutAsMain = "MUT_TEST_AS_MAIN"

// mutantTakes is how much later each look of the inner mut at its clock is, a duration.
const mutantTakes = "MUT_TEST_MUTANT_TAKES"

func TestLoadForeignSpec(t *testing.T) {
	t.Parallel()
	o := opts{testArgs: []string{"go", "test"}}
	edits, err := loadEdits(o, strings.NewReader("FILE x.go\nOLD\nold\nNEW\nnew\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(edits) != 1 || edits[0].Files[0] != "x.go" || edits[0].Old != "old" || edits[0].New != "new" {
		t.Fatalf("edits = %#v", edits)
	}
}

func TestMain(m *testing.M) {
	if os.Getenv(mutAsMain) == "1" {
		// The test commands mut runs must not start as mut themselves.
		_ = os.Unsetenv(mutAsMain)
		main()
		os.Exit(0)
	}
	if slices.Contains(os.Args, groupFlag) { // the inner mut, started by a test's graft
		if value := os.Getenv(mutantTakes); value != "" {
			step, err := time.ParseDuration(value)
			if err != nil {
				panic(err)
			}
			var elapsed time.Duration
			sinceStart = func(time.Time) time.Duration {
				elapsed += step
				return elapsed
			}
		}
		main()
		os.Exit(0)
	}
	if len(os.Args) > 1 && !hasTestFlag(os.Args[1:]) {
		// Started as mut without the switch: running the tests again here
		// would make every mut call spawn the whole suite.
		fmt.Fprintln(os.Stderr, "mut test binary started without -test.* flags and without "+mutAsMain+"=1")
		os.Exit(2)
	}
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	mutBinary = exe
	os.Exit(m.Run())
}

func hasTestFlag(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-test.") {
			return true
		}
	}
	return false
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

// What graft says of its waits comes out while it runs: the script goes on once the test has seen it.
func TestGraftWaitsAreToldAtOnce(t *testing.T) {
	t.Parallel()
	release := filepath.Join(t.TempDir(), "release")
	group := strings.Repeat("SGVsbG8+", 9000)
	lines := []string{
		"graft: exec: heavy, on other",
		"graft: waiting in the load.lock queue behind graft test (starting a heavy task), pid 7 (2 ahead)",
		"graft: waiting in the load.lock queue: exec has not started; tasks ahead: 2",
		"graft: exec: runnable 40 above 24, waiting",
		"ждёт очереди PC 1 мин",
		"ждёт замка PC 2 мин",
		"graft: exec: heavy, admitted after 12.345s",
		"# example.com/m [build failed] waiting",
		"graft: exec: /bin/mut --group " + group + " -- ./... on other has not finished in 30m0s, still waiting for it (its waits included)",
		"graft: exec: the tests wrote files there: a.txt",
	}
	want := slices.Concat(lines[1:7], []string{"graft: exec: /bin/mut --group … -- ./... on other has not finished in 30m0s, still waiting for it (its waits included)"})
	last := "graft: gate: heavy, admitted after 0.000s" // no end of line
	in := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(in, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", `cat "$1" >&2; printf 'graft: gate: hea' >&2; echo verdict; until [ -e "$2" ]; do sleep 0.01; done; printf 'vy, admitted after 0.000s' >&2`, "sh", in, release)
	var told []string
	run := runRelayed(cmd, nil, func([]byte) {}, writerFunc(func(p []byte) (int, error) {
		told = append(told, string(p))
		if len(told) == len(want) {
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Error(err)
			}
		}
		return len(p), nil
	}))
	if all := strings.Join(lines, "\n") + "\n" + last; run.err != nil || ctx.Err() != nil || run.stderr != all {
		t.Errorf("%v %v: %d bytes of stderr, want %d", run.err, ctx.Err(), len(run.stderr), len(all))
	}
	if got := strings.Join(told, ""); got != strings.Join(append(want, last), "\n")+"\n" {
		t.Errorf("told %.2000q", got)
	}
}

// mut itself tells the waits of both its graft runs, that of the group and that of the tests in it.
func TestMutTellsTheWaitsOfGraft(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, sumsRight)
	release := filepath.Join(f.dir, "release")
	f.graftScript(t, "while [ \"$1\" != -- ]; do shift; done\nshift\n"+
		"if [ -n \"${GRAFT_ADMITTED-}\" ]; then echo 'graft: exec: heavy, admitted after 0.000s' >&2; exec \"$@\"; fi\n"+
		"echo 'graft: waiting in the load.lock queue' >&2\nuntil [ -e '"+release+"' ] || [ ! -d '"+f.dir+"' ]; do sleep 0.01; done\nexport GRAFT_ADMITTED=1\nexec \"$@\"\n")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, mutBinary, "--local", "a + b", "a - b", "calc.go", "--", "./...")
	cmd.Dir, cmd.Env = f.dir, mutEnv(t, f.bin)
	var stderr bytes.Buffer
	cmd.Stderr = writerFunc(func(p []byte) (int, error) { // graft goes on after its first line is here
		_, _ = stderr.Write(p)
		return len(p), os.WriteFile(release, nil, 0o600)
	})
	out, err := cmd.Output()
	want := "graft: waiting in the load.lock queue\n" + strings.Repeat("graft: exec: heavy, admitted after 0.000s\n", 2)
	if err != nil || stderr.String() != want || !strings.Contains(string(out), "killed: FAIL TestAdd") {
		t.Errorf("%v %v: stderr %q, stdout %q", err, ctx.Err(), stderr.String(), out)
	}
}

type fixture struct {
	dir, src, path string
	original       []byte
	mtime          time.Time
	bin            string
}

func newFixture(t *testing.T, test string) *fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fixture\n\ngo 1.26.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	src := "package calc\nfunc Add(a, b int) int { return a + b }\n"
	path := filepath.Join(dir, "calc.go")
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "calc_test.go"), []byte(test), 0644); err != nil {
		t.Fatal(err)
	}
	graftDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(graftDir, 0755); err != nil {
		t.Fatal(err)
	}
	graft := filepath.Join(graftDir, "graft")
	// Как настоящий graft --heavy: справочная строка о потолке на каждом прогоне — не упор в него.
	script := "#!/bin/sh\n" +
		// The switch that makes the test binary act as mut must not reach the commands mut runs.
		"if [ -n \"${" + mutAsMain + "+set}\" ]; then echo '" + mutAsMain + " reached the test command' >&2; exit 99; fi\n" +
		"if [ -n \"${MUT_CAPTURE_ENV-}\" ]; then if [ \"${GRAFT_ADMITTED+x}\" = x ]; then printf 'admitted:%s\\n' \"$GRAFT_ADMITTED\"; else printf 'admitted:unset\\n'; fi >> \"$MUT_CAPTURE_ENV\"; printf 'priority:%s\\n' \"${GRAFT_PRIORITY-}\" >> \"$MUT_CAPTURE_ENV\"; fi\n" +
		"echo 'graft: exec: moved to graft-heavy-1.scope (memory ceiling 10 GiB: 34% of RAM, the default)' >&2\nwhile [ \"$1\" != -- ]; do shift; done\nshift\n" +
		"export GRAFT_ADMITTED=1\nexec \"$@\"\n"
	if err := os.WriteFile(graft, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	f := &fixture{dir: dir, src: src, path: path, original: []byte(src), bin: graftDir}
	f.stamp(t)
	return f
}
func (f *fixture) stamp(t *testing.T) {
	t.Helper()
	now := time.Unix(1700000000, 123456789)
	if err := os.Chtimes(f.path, now, now); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.mtime = st.ModTime()
}
func (f *fixture) run(t *testing.T, args ...string) (string, int) {
	out, er, code := f.runWithEnv(t, nil, args...)
	if er != "" {
		t.Logf("stderr: %s", er)
	}
	return out, code
}

func (f *fixture) runWithEnv(t *testing.T, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(mutBinary, args...)
	cmd.Dir = f.dir
	cmd.Env = append(mutEnv(t, f.bin), extraEnv...)
	var out, er bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &er
	err := cmd.Run()
	code := 0
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return strings.TrimSpace(out.String()), er.String(), code
}

func mutEnv(t *testing.T, bin string) []string {
	t.Helper()
	var env []string
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "PATH=") || strings.HasPrefix(value, "TMPDIR=") ||
			strings.HasPrefix(value, "GRAFT_ADMITTED=") || strings.HasPrefix(value, "GRAFT_PRIORITY=") ||
			strings.HasPrefix(value, "MUT_CAPTURE_ENV=") {
			continue
		}
		env = append(env, value)
	}
	// Most of the time of these tests goes to the builds of go test: with -trimpath equal fixtures share compiled
	// packages, whatever folder each lies in, and -s leaves out what only a debugger reads.
	return append(env, "GOFLAGS=-trimpath -ldflags=-s", "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+t.TempDir(), mutAsMain+"=1")
}

// fakeGo puts a go ahead of the real one, for tests of how mut calls graft and go rather than of what go answers. The
// package fixture has one test, TestAdd: it passes if the shell command check does.
func (f *fixture) fakeGo(t *testing.T, check string) {
	t.Helper()
	script := `#!/bin/sh
case "$1" in env) echo "${GOFLAGS-}"; exit;; test) ;; *) echo "no go $1 here" >&2; exit 2;; esac
if ` + check + `; then result=pass code=0; else result=fail code=1; fi
printf '{"Action":"%s","Package":"fixture","Test":"TestAdd"}\n' run "$result"
printf '{"Action":"%s","Package":"fixture"}\n' "$result"
exit "$code"
`
	if err := os.WriteFile(filepath.Join(f.bin, "go"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
}

// sumsRight is the check of goodTest for fakeGo: only these two forms of Add add.
const sumsRight = `grep -qE 'return (a [+] b|b [+] a) ' calc.go`

func (f *fixture) unchanged(t *testing.T) {
	t.Helper()
	got, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, f.original) {
		t.Fatalf("source changed: %q", got)
	}
	st, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(f.mtime) {
		t.Fatalf("mtime changed: got %v want %v", st.ModTime(), f.mtime)
	}
}

const goodTest = "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){if Add(2,3)!=5{t.Fatalf(\"got %d\",Add(2,3))}}\n"

func TestGraftAdmitted(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("environment admission check runs in graft test-heavy")
	}
	f := newFixture(t, goodTest)
	f.fakeGo(t, sumsRight)
	spec := filepath.Join(f.dir, "spec")
	body := "calc.go\n<<<<<<< SEARCH\na + b\n=======\na - b\n>>>>>>> REPLACE\n\ncalc.go\n<<<<<<< SEARCH\na + b\n=======\nb + a\n>>>>>>> REPLACE\n"
	if err := os.WriteFile(spec, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(f.dir, "graft-env")
	baseOut, baseErr, baseCode := f.runWithEnv(t, nil, "--local", "-F", spec, "--", "./...")
	admitted := []string{"GRAFT_ADMITTED=1", "GRAFT_PRIORITY=x", "MUT_CAPTURE_ENV=" + capture}
	wrappedOut, wrappedErr, wrappedCode := f.runWithEnv(t, admitted, "--local", "-F", spec, "--", "./...")
	if baseOut != wrappedOut || baseCode != wrappedCode {
		t.Fatalf("admitted changed result: baseline (%d, %q), admitted (%d, %q)", baseCode, baseOut, wrappedCode, wrappedOut)
	}
	const warning = "mut: outer graft exec --heavy is unnecessary; mut queues by itself\n"
	if strings.Count(wrappedErr, warning) != 1 {
		t.Fatalf("warning count = %d, stderr %q", strings.Count(wrappedErr, warning), wrappedErr)
	}
	if strings.Contains(baseErr, warning) {
		t.Fatalf("warning without GRAFT_ADMITTED: %q", baseErr)
	}
	// graft treats an empty value as not admitted, so mut stays quiet about it.
	if _, emptyErr, _ := f.runWithEnv(t, []string{"GRAFT_ADMITTED="}, "-F", spec, "--", "./..."); strings.Contains(emptyErr, warning) {
		t.Fatalf("warning with empty GRAFT_ADMITTED: %q", emptyErr)
	}
	if strings.Replace(wrappedErr, warning, "", 1) != baseErr {
		t.Fatalf("stderr differs beyond warning: baseline %q, admitted %q", baseErr, wrappedErr)
	}
	gotEnv, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	want := "admitted:unset\npriority:x\n" + strings.Repeat("admitted:1\npriority:x\n", 3)
	if string(gotEnv) != want {
		t.Fatalf("child graft environment = %q", gotEnv)
	}
	f.unchanged(t)
}

func TestKilled(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 0 || !strings.Contains(out, "killed: FAIL TestAdd (") || strings.Contains(out, "without the mutant") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}
func TestSurvivedNoop(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	out, code := f.run(t, "a + b", "b + a", "calc.go", "--", "./...")
	if code != 1 || !strings.Contains(out, "survived: ok ") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}
func TestBuildFailed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	out, code := f.run(t, "a + b", "a +", "calc.go", "--", "./...")
	if code != 2 || !strings.Contains(out, "build failed") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// The words of a failed build in what a test prints are its output: the mutant is killed, not an error.
func TestBuildFailedWordsInTestOutput(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "package calc\nimport (\"fmt\"; \"testing\")\nfunc TestAdd(t *testing.T){if Add(2,3)!=5{fmt.Println(\"FAIL\\tx [build failed]\"); t.Error(\"FAIL x [setup failed]\")}}\n")
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 0 || !strings.Contains(out, "killed: FAIL TestAdd") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// go may name a failed build only in words, without the field of the event.
func TestBuildFailedByWords(t *testing.T) {
	t.Parallel()
	for _, words := range []string{"[build failed]", "[setup failed]"} {
		events := []event{{Action: "output", Package: "x", Output: "FAIL\tx " + words + "\n"}, {Action: "fail", Package: "x"}}
		if v := classify(events, "", 1); v.Code != 2 || !strings.Contains(v.Text, "build failed") {
			t.Errorf("%s: %+v", words, v)
		}
	}
}

// A package go could not set up is a failed build.
func TestSetupFailed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	out, code := f.run(t, "package calc\n", "package calc\nimport _ \"nosuch\"\n", "calc.go", "--", "./...")
	if code != 2 || !strings.Contains(out, "build failed") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}
func TestNoMatch(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	out, code := f.run(t, "missing", "x", "calc.go", "--", "./...")
	if code != 2 || !strings.Contains(out, "error:") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}
func TestNoTestRan(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "-run", "NoSuchTest", "./...")
	if code != 2 || !strings.Contains(out, "no test ran") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// go takes -C only as the first flag, so the flags of mut go after it; the mutated file is still named from the
// folder of the call.
func TestChdirStaysFirst(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	cmd := exec.Command(mutBinary, "a + b", "a - b", filepath.Join(filepath.Base(f.dir), "calc.go"), "--", "-C", filepath.Base(f.dir), "-run", "TestAdd", ".")
	cmd.Dir = filepath.Dir(f.dir)
	cmd.Env = mutEnv(t, f.bin)
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "killed: FAIL TestAdd") {
		t.Errorf("%v %s", err, out)
	}
	f.unchanged(t)
	// The other forms go takes: with -n it reads the arguments and finds the package, and builds nothing.
	for _, chdir := range [][]string{{"-C=" + filepath.Base(f.dir)}, {"--C", filepath.Base(f.dir)}, {"--C=" + filepath.Base(f.dir)}} {
		got := testArgs(append(slices.Clone(chdir), "-n", "-run", "TestAdd", "."), "")
		if want := append(slices.Clone(chdir), "-timeout=0", "-count=1", "-json", "-n", "-run", "TestAdd", "."); !slices.Equal(got, want) {
			t.Errorf("%q: go test %q, want %q", chdir, got, want)
		}
		cmd := exec.Command("go", append([]string{"test"}, got...)...)
		cmd.Dir = filepath.Dir(f.dir)
		cmd.Env = mutEnv(t, f.bin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("go test %q: %v %s", got, err, out)
		}
	}
}

// A run go or graft refused says why, not that -run matched nothing.
func TestRefusedRunShowsReason(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-run", "TestAdd", "-C", ".", "./..."}, "-C flag must be first flag"},
		{[]string{"-count=many", "./..."}, `invalid value "many" for flag -count`},
	} {
		out, code := f.run(t, append([]string{"a + b", "a - b", "calc.go", "--"}, c.args...)...)
		if code != 2 || !strings.Contains(out, c.want) || strings.Contains(out, "check -run") || strings.Contains(out, "memory ceiling") {
			t.Errorf("%q: got %d %q", c.args, code, out)
		}
		f.unchanged(t)
	}
	if v := classify(nil, "graft: exec: heavy\ngraft: no such profile\n", 2); v.Code != 2 || !strings.Contains(v.Text, "no such profile") {
		t.Errorf("refused by graft: %+v", v)
	}
	// what go says before the reason does not hide it
	if v := classify(nil, strings.Repeat("go: downloading x v1.0.0\n", 9)+"go: x v1.0.0: checksum mismatch\n", 1); !strings.Contains(v.Text, "checksum mismatch") {
		t.Errorf("a reason after other lines: %+v", v)
	}
}

// A run whose tests were all skipped tested nothing: the mutant did not survive
// them, and the answer names the skip reason.
func TestAllSkipped(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){t.Skip(\"SAMPLE_VAR empty\")}\n")
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 2 || !strings.Contains(out, "every test skipped") || !strings.Contains(out, "SAMPLE_VAR empty") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// A parent whose subtests were all skipped passes; whether it checked anything
// itself is unknown, so a survivor says that only parents passed.
func TestAllSubtestsSkipped(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){for _, n := range []string{\"one\", \"two\"} {t.Run(n, func(t *testing.T){t.SkipNow()})}}\n")
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 1 || !strings.Contains(out, "(only parent tests passed, 2 skipped: TestAdd/one TestAdd/two)") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// A parent that checks the code itself kills the mutant though its subtests
// are skipped.
func TestParentKillsBesideSkippedSubtests(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){if Add(1,2)!=3 {t.Fatal(\"sum\")}; t.Run(\"one\", func(t *testing.T){t.Skip(\"need SAMPLE_VAR\")})}\n")
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 0 || !strings.Contains(out, "killed: FAIL TestAdd (") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// A skip that prints nothing is named as such.
func TestSkipWithoutReason(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){t.SkipNow()}\n")
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 2 || !strings.Contains(out, "every test skipped (TestAdd: no reason printed)") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// A survivor beside skipped tests names them: the skipped one may be the test
// that would have caught the mutant.
func TestSurvivedBesideSkipped(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	skip := "package calc\nimport \"testing\"\nfunc TestSub(t *testing.T){t.Skip(\"no sample service\")}\n"
	if err := os.WriteFile(filepath.Join(f.dir, "sub_test.go"), []byte(skip), 0644); err != nil {
		t.Fatal(err)
	}
	out, code := f.run(t, "a + b", "b + a", "calc.go", "--", "./...")
	if code != 1 || !strings.Contains(out, "survived: ok ") || !strings.Contains(out, "1 skipped: TestSub") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

func TestFailsWithoutMutant(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T){t.Fatal(\"baseline\")}\n")
	out, code := f.run(t, "a + b", "b + a", "calc.go", "--", "./...")
	if code != 2 || !strings.Contains(out, "fails without the mutant") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}
func TestFailureNames(t *testing.T) {
	t.Parallel()
	got := failureNames([]failure{{PackageName: "a", TestName: "TestOne"}, {PackageName: "a"}, {PackageName: "b"}, {PackageName: "a", TestName: "TestTwo"}})
	if want := "TestOne (a), b, TestTwo (a)"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestKilledBesideRedTest(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	red := "package calc\nimport \"testing\"\nfunc TestAARed(t *testing.T) { t.Fatal(\"baseline red\") }\n"
	if err := os.WriteFile(filepath.Join(f.dir, "a_test.go"), []byte(red), 0644); err != nil {
		t.Fatal(err)
	}
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 0 || !strings.Contains(out, "killed: FAIL TestAdd (") || !strings.Contains(out, "\nfail without the mutant too: TestAARed (") {
		t.Fatalf("got %d %q", code, out)
	}
	spec := filepath.Join(f.dir, "spec")
	body := "calc.go\n<<<<<<< SEARCH\na + b\n=======\na - b\n>>>>>>> REPLACE\n<<<<<<< SEARCH\na + b\n=======\na * b\n>>>>>>> REPLACE\n"
	if err := os.WriteFile(spec, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = f.run(t, "-F", spec, "--", "./...")
	if code != 0 || strings.Count(out, " killed: ") != 2 || strings.Count(out, "TestAARed") != 1 {
		t.Fatalf("two mutants: got %d %q", code, out)
	}
	f.unchanged(t)
}

// mut -h prints the usage and exits 0 as a process of its own.
func TestHelpExitsZero(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	out, code := f.run(t, "-h")
	if code != 0 || !strings.Contains(out, "mut [-F SPEC]") {
		t.Fatalf("code %d, output %q", code, out)
	}
}

// start runs mut in the background, in a process group of its own.
func (f *fixture) start(t *testing.T, args ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(mutBinary, args...)
	cmd.Dir = f.dir
	cmd.Env = mutEnv(t, f.bin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := proc.StopChildGroup(cmd, 0, syscall.SIGKILL); err != nil {
			t.Errorf("clean mut's process group: %v", err)
		}
	})
	return cmd, &out
}

func TestInterrupt(t *testing.T) {
	t.Parallel()
	test := `package calc
import("os";"time";"testing")
func TestAdd(t *testing.T){os.WriteFile("started",[]byte("yes"),0600);for i:=0;i<300;i++{time.Sleep(100*time.Millisecond)}}
`
	f := newFixture(t, test)
	cmd, out := f.start(t, "a + b", "a - b", "calc.go", "--", "./...")
	waitForMarker(t, filepath.Join(f.dir, "started"))
	// The whole group gets it, as from the terminal on Ctrl-C.
	if _, err := proc.StopChild(cmd.Process.Pid, 20*time.Second, func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
	}); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 130 {
		t.Fatalf("exit %v output %q", err, out.String())
	}
	if !strings.Contains(out.String(), "interrupted") {
		t.Fatalf("output %q", out.String())
	}
	f.unchanged(t)
}

func TestSignalWaitsForGraftButNotItsDetachedChild(t *testing.T) {
	if os.Getenv("MUT_SIGNAL_HELPER") == "1" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		defer signal.Stop(signals)
		r := runner{graft: []string{os.Getenv("MUT_FAKE_GRAFT")}, args: []string{"./..."}, sigc: signals}
		verdict := r.runTests(os.Getenv("MUT_SOURCE"), nil)
		os.Exit(verdict.Code)
	}
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	pidFile := filepath.Join(dir, "sleep.pid")
	fakeGraft := filepath.Join(dir, "graft")
	script := "#!/bin/sh\n" +
		"sleep 30 </dev/null >/dev/null 2>&1 &\n" +
		"echo $! > \"$MUT_SLEEP_PID\"\n" +
		"echo ready > \"$MUT_READY\"\n" +
		"trap 'exit 143' TERM\n" +
		"while :; do wait; done\n"
	if err := os.WriteFile(fakeGraft, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalWaitsForGraftButNotItsDetachedChild$")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	helperTmp := t.TempDir()
	cmd.Env = append(os.Environ(), "MUT_SIGNAL_HELPER=1", "MUT_FAKE_GRAFT="+fakeGraft, "MUT_SOURCE="+newFixture(t, goodTest).path, "MUT_READY="+ready, "MUT_SLEEP_PID="+pidFile, "TMPDIR="+helperTmp)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := proc.StopChildGroup(cmd, 0, syscall.SIGKILL); err != nil {
			t.Errorf("clean helper process group: %v", err)
		}
	})
	waitForMarker(t, ready)
	start := time.Now()
	if err := proc.SignalChild(cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 143 {
		t.Fatalf("mut exit: %v, want 143", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("mut waited for the detached child: %v", elapsed)
	}
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil {
		t.Fatal(err)
	}
	stat, err := proc.ReadStat("/proc", pid)
	if err != nil || stat.State == "Z" || stat.State == "X" {
		t.Fatalf("detached child was not left for group cleanup: stat=%+v err=%v", stat, err)
	}
	noLeftovers(t, helperTmp)
}

// The terminal gives Ctrl-C to the child too, so the first interrupt is not relayed; a signal after it must be.
func TestSignalAfterInterruptReachesGraft(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	fakeGraft := filepath.Join(dir, "graft")
	script := "#!/bin/sh\ntrap 'exit 143' TERM\necho ready > '" + ready + "'\nfor i in $(seq 100); do sleep 0.1; done\n"
	if err := os.WriteFile(fakeGraft, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	signals := make(chan os.Signal, 2)
	result := make(chan verdict, 1)
	source := newFixture(t, goodTest).path
	go func() {
		r := runner{graft: []string{fakeGraft}, args: []string{"./..."}, sigc: signals}
		result <- r.runTests(source, nil)
	}()
	waitForMarker(t, ready)
	signals <- os.Interrupt
	signals <- syscall.SIGTERM
	select {
	case got := <-result:
		if got.Code != 130 || !strings.Contains(got.Text, "interrupted") {
			t.Fatalf("verdict %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("the second signal did not stop graft")
		<-result // the fake graft ends by itself
	}
}

// noLeftovers fails when a process that ran with TMPDIR=dir left anything there.
func noLeftovers(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) > 0 {
		t.Fatalf("left in TMPDIR: %v", names)
	}
}

func waitForMarker(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("marker did not appear: %s", path)
}

func TestSpecMultiple(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	spec := filepath.Join(f.dir, "spec")
	body := "calc.go\n<<<<<<< SEARCH\na + b\n=======\na - b\n>>>>>>> REPLACE\n<<<<<<< SEARCH\na + b\n=======\nb + a\n>>>>>>> REPLACE\n"
	if err := os.WriteFile(spec, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	out, code := f.run(t, "-F", spec, "--", "./...")
	lines := strings.Split(out, "\n")
	if code != 1 || len(lines) != 2 || !strings.HasPrefix(lines[0], "calc.go:2 killed:") || !strings.HasPrefix(lines[1], "calc.go:2 survived:") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// The time limit of go test is off by default; the caller's own, in GOFLAGS or, later and so stronger, in the
// arguments, stays.
func TestTimeLimitOfTests(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		goFlags string
		args    []string
		want    string
	}{
		{"", []string{"./..."}, "test -timeout=0 -count=1 -json ./..."},
		{"", []string{"-timeout", "3m", "./..."}, "test -timeout=0 -count=1 -json -timeout 3m ./..."},
		{"", []string{"--timeout=3m", "./..."}, "test -timeout=0 -count=1 -json --timeout=3m ./..."},
		{"", []string{"-test.timeout=3m", "./..."}, "test -timeout=0 -count=1 -json -test.timeout=3m ./..."},
		{"-mod=mod -timeout=4m", []string{"./..."}, "test -timeout=4m -count=1 -json ./..."},
		{"-timeout=4m", []string{"-timeout=3m", "./..."}, "test -timeout=4m -count=1 -json -timeout=3m ./..."},
		{"-test.timeout=4m", []string{"./..."}, "test -timeout=4m -count=1 -json ./..."},
		{"", []string{".", "-args", "-json", "-count=3"}, "test -timeout=0 -count=1 -json . -args -json -count=3"},
	} {
		f := newFixture(t, goodTest)
		seen := filepath.Join(f.dir, "seen")
		script := "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nshift\n[ \"$1\" = go ] || exec \"$@\"\nshift\necho \"$@\" >> '" + seen + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(f.bin, "graft"), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		f.runWithEnv(t, []string{"GOFLAGS=" + c.goFlags}, append([]string{"a + b", "a - b", "calc.go", "--"}, c.args...)...)
		got, err := os.ReadFile(seen)
		if err != nil || strings.TrimSpace(string(got)) != c.want {
			t.Errorf("GOFLAGS=%q %q: go %q, want %q (%v)", c.goFlags, c.args, got, c.want, err)
		}
	}
}

// A package stopped at the time limit has not judged the mutant, whatever else failed in the run. The package that
// hangs shortens the limit for itself: the other one keeps a limit that a busy machine does not reach.
// The test prints 1014 bytes without a newline: go test then splits its own line of the limit between two events.
func TestTimeLimitIsNotKilled(t *testing.T) {
	if testing.Short() {
		t.Skip("time limit classification check runs in graft test-heavy")
	}
	for name, hangsOn := range map[string]string{"with the mutant": "!=5", "without the mutant": "==5"} {
		f := newFixture(t, goodTest)
		sub := filepath.Join(f.dir, "sub")
		if err := os.Mkdir(sub, 0755); err != nil {
			t.Fatal(err)
		}
		hang := `package sub
import ("fixture";"flag";"fmt";"os";"strings";"testing";"time")
var hangs = calc.Add(2,3)` + hangsOn + `
func TestMain(m *testing.M){flag.Parse();if hangs{flag.Set("test.timeout","50ms")};os.Exit(m.Run())}
func TestHang(t *testing.T){if hangs{fmt.Print(strings.Repeat("x", 1014));time.Sleep(time.Minute)}}
`
		if err := os.WriteFile(filepath.Join(sub, "sub_test.go"), []byte(hang), 0644); err != nil {
			t.Fatal(err)
		}
		out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "-timeout", "50s", "./...")
		if code != 2 || !strings.Contains(out, "error: go test stopped fixture/sub at its time limit") {
			t.Errorf("%s: got %d %q", name, code, out)
		}
		f.unchanged(t)
	}
	// Beside the killed one a package without a test for -run is no error either.
	f := newFixture(t, goodTest)
	sub := filepath.Join(f.dir, "sub")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "sub_test.go"), []byte("package sub\nimport \"testing\"\nfunc TestOther(t *testing.T){}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "-timeout", "50s", "-run", "TestAdd", "./..."); code != 0 || !strings.HasPrefix(out, "killed: FAIL TestAdd ") {
		t.Errorf("an ordinary failure under a limit: got %d %q", code, out)
	}
	f.unchanged(t)
}

func TestMemoryCeiling(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	script := `#!/bin/sh
case "$(cat calc.go)" in *"a - b"*) echo "graft: heavy scope x hit its memory ceiling 1G (default): the kernel killed 1 process(es) during this step" >&2; exit 1;; esac
while [ "$1" != -- ]; do shift; done
shift
exec "$@"
`
	if err := os.WriteFile(filepath.Join(f.bin, "graft"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./...")
	if code != 0 || !strings.Contains(out, "killed: memory ceiling (") {
		t.Fatalf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// Tests on the project database get its DSN only through graft exec --test-db.
func TestTestDBRunsThroughGraftTestDB(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, `[ -n "${TEST_DB_DSN-}" ] && `+sumsRight)
	script := `#!/bin/sh
while [ "$1" != -- ]; do [ "$1" = --test-db ] && export TEST_DB_DSN=postgres://test; shift; done
shift
exec "$@"
`
	if err := os.WriteFile(filepath.Join(f.bin, "graft"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if out, code := f.run(t, "--test-db", "a + b", "a - b", "calc.go", "--", "./..."); code != 0 || !strings.HasPrefix(out, "killed") {
		t.Fatalf("with --test-db: %d %q", code, out)
	}
	if out, code := f.run(t, "--test-db", "a + b", "a + b", "calc.go", "--", "./..."); code != 1 || !strings.HasPrefix(out, "survived") {
		t.Fatalf("empty edit with --test-db: %d %q", code, out)
	}
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 2 || !strings.Contains(out, "fails without the mutant") {
		t.Fatalf("without --test-db: %d %q", code, out)
	}
	f.unchanged(t)
}

// A heavy run moved to another machine sees only the variables named with
// graft's --env; mut passes each --env NAME on, and only those.
func TestEnvPassesNamedVariablesToGraft(t *testing.T) {
	f := newFixture(t, goodTest)
	f.fakeGo(t, `[ "${SAMPLE_VAR-}" = 1 ] && [ -z "${OTHER_VAR-}" ] && `+sumsRight)
	// Как graft на чужой машине: переменные вызывающего доходят, только если названы через --env.
	script := `#!/bin/sh
keep=" "
while [ "$1" != -- ]; do [ "$1" = --env ] && { shift; keep="$keep$1 "; }; shift; done
shift
case "$keep" in *" SAMPLE_VAR "*) ;; *) unset SAMPLE_VAR;; esac
case "$keep" in *" OTHER_VAR "*) ;; *) unset OTHER_VAR;; esac
exec "$@"
`
	if err := os.WriteFile(filepath.Join(f.bin, "graft"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAMPLE_VAR", "1")
	t.Setenv("OTHER_VAR", "1")
	if out, code := f.run(t, "--env", "SAMPLE_VAR", "a + b", "a - b", "calc.go", "--", "./..."); code != 0 || !strings.HasPrefix(out, "killed") {
		t.Fatalf("with --env SAMPLE_VAR: %d %q", code, out)
	}
	if out, code := f.run(t, "--env=SAMPLE_VAR", "a + b", "a + b", "calc.go", "--", "./..."); code != 1 || !strings.HasPrefix(out, "survived") {
		t.Fatalf("empty edit with --env=SAMPLE_VAR: %d %q", code, out)
	}
	if out, code := f.run(t, "a + b", "a - b", "calc.go", "--", "./..."); code != 2 || !strings.Contains(out, "fails without the mutant") {
		t.Fatalf("without --env: %d %q", code, out)
	}
	if out, code := f.run(t, "--env", "SAMPLE_VAR", "--env", "OTHER_VAR", "a + b", "a - b", "calc.go", "--", "./..."); code != 2 || !strings.Contains(out, "fails without the mutant") {
		t.Fatalf("both variables passed: %d %q", code, out)
	}
	f.unchanged(t)
}

func TestEnvRejectsAssignmentsAndBadNames(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--env"}, {"--env", "FOO=1"}, {"--env="}, {"--env", "1FOO"}, {"--env", "FOO-BAR"}} {
		if _, err := parseArgs(append(args, "--", "./...")); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
	o, err := parseArgs([]string{"--env", "A_1", "--env=b", "--", "./..."})
	if err != nil || strings.Join(o.env, ",") != "A_1,b" {
		t.Fatalf("valid names: %v %q", err, o.env)
	}
}

// A group queues once, with --local only for tests that need this machine; the baseline and every mutant stay where
// the group is.
func TestGraftArgv(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, sumsRight)
	spec := filepath.Join(f.dir, "spec")
	body := "calc.go\n<<<<<<< SEARCH\na + b\n=======\na - b\n>>>>>>> REPLACE\n\ncalc.go\n<<<<<<< SEARCH\na + b\n=======\na * b\n>>>>>>> REPLACE\n"
	if err := os.WriteFile(spec, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(f.dir, "argv")
	script := `#!/bin/sh
for a in "$@"; do printf '[%s]' "$a" >> "$MUT_TEST_ARGV"; done
echo >> "$MUT_TEST_ARGV"
while [ "$1" != -- ]; do shift; done
shift
exec "$@"
`
	if err := os.WriteFile(filepath.Join(f.bin, "graft"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		flags       []string
		group, want string // the flags of the group's admission and of each test run in it
	}{
		{nil, "", "[--local]"},
		{[]string{"--local"}, "[--local]", "[--local]"},
		{[]string{"--past-load", "ticket 7, the owner's yes"}, "[--past-load][ticket 7, the owner's yes]", "[--local]"},
		{[]string{"--past-load=a=b"}, "[--past-load][a=b]", "[--local]"},
		{[]string{"--test-db"}, "[--test-db]", "[--local][--test-db]"},
		{[]string{"--env", "SAMPLE_VAR", "--test-db", "--local", "--past-load", "r"}, "[--past-load][r][--local][--env][SAMPLE_VAR]",
			"[--local][--test-db][--env][SAMPLE_VAR]"},
	} {
		if err := os.WriteFile(log, nil, 0600); err != nil {
			t.Fatal(err)
		}
		args := append(slices.Clone(c.flags), "-F", spec, "--", "./...")
		out, _, code := f.runWithEnv(t, []string{"MUT_TEST_ARGV=" + log}, args...)
		if code != 0 || strings.Count(out, "killed") != 2 {
			t.Errorf("%q: %d %q", c.flags, code, out)
		}
		got, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		admission, runs, _ := strings.Cut(string(got), "\n")
		if want := "[exec][--heavy]" + c.group + "[--][" + mutBinary + "]"; !strings.HasPrefix(admission, want) {
			t.Errorf("%q: the group's graft argv\n%s\nwant it to start with\n%s", c.flags, admission, want)
		}
		// Мутант, база, второй мутант.
		line := "[exec][--heavy]" + c.want + "[--][go][test][-timeout=0][-count=1][-json][./...]\n"
		if runs != strings.Repeat(line, 3) {
			t.Errorf("%q: graft argv\n%swant 3 of\n%s", c.flags, runs, line)
		}
		f.unchanged(t)
	}
}

// graft refuses such reasons too, but only after a wait in the queue.
func TestPastLoadNeedsReason(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	started := filepath.Join(f.dir, "graft-started")
	if err := os.WriteFile(filepath.Join(f.bin, "graft"), []byte("#!/bin/sh\n: > "+started+"\nexit 125\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{{"--past-load", ""}, {"--past-load", " \t"}, {"--past-load="}, {"--past-load", "--local"}, {"--past-load=-x"}, {"--past-load"}} {
		args := append(slices.Clone(flags), "a + b", "a - b", "calc.go", "--", "./...")
		if len(flags) == 1 && flags[0] == "--past-load" {
			args = flags
		}
		out, stderr, code := f.runWithEnv(t, nil, args...)
		if code != 2 || out != "" || !strings.HasPrefix(stderr, "mut: --past-load ") {
			t.Errorf("%q: %d %q %q", flags, code, out, stderr)
		}
	}
	if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("graft was started: %v", err)
	}
	f.unchanged(t)
}

func TestValueFlags(t *testing.T) {
	t.Parallel()
	for args, want := range map[string]string{
		"-F": "-F needs a value", "--env": "--env needs a variable name", "--past-load": "--past-load needs a reason",
		"-x": "unknown flag -x", "--test-db=1": "unknown flag --test-db=1", "--local=1": "unknown flag --local=1",
	} {
		if _, err := parseArgs([]string{args}); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", args, err, want)
		}
	}
	for _, args := range [][]string{{"-F", "s"}, {"-F=s"}} {
		if o, err := parseArgs(append(args, "--local", "--", "./...")); err != nil || o.spec != "s" || !o.local {
			t.Errorf("%q: %+v %v", args, o, err)
		}
	}
}

// The help shows only spec rules mut follows: no "sub FILE" form, and blocks do
// not build on each other.
func TestUsageHasNoSubOnlyRules(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"sub FILE", "previous blocks", "FILE..."} {
		if strings.Contains(usage, s) {
			t.Errorf("mut usage mentions %q", s)
		}
	}
}
