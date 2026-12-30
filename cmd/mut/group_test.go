package main

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/edit"
)

const fiveMutants = `calc.go
<<<<<<< SEARCH
a + b
=======
a - b
>>>>>>> REPLACE
<<<<<<< SEARCH
a + b
=======
b + a
>>>>>>> REPLACE
<<<<<<< SEARCH
no such text
=======
x
>>>>>>> REPLACE
<<<<<<< SEARCH
a + b
=======
a +
>>>>>>> REPLACE
<<<<<<< SEARCH
a + b
=======
a * b
>>>>>>> REPLACE
`

func (f *fixture) graftScript(t *testing.T, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.bin, "graft"), []byte("#!/bin/sh\n"+script), 0755); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) spec(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(f.dir, "spec")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGroupQueuesOnce(t *testing.T) {
	t.Parallel()
	red := "func TestRed(t *testing.T){t.Fatal(\"red without a mutant too\")}\n"
	f := newFixture(t, goodTest+red)
	spec := f.spec(t, fiveMutants)
	queue := filepath.Join(f.dir, "queue")
	f.graftScript(t, "[ -n \"${GRAFT_ADMITTED-}\" ] || echo admitted >> '"+queue+"'\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexport GRAFT_ADMITTED=1\nexec \"$@\"\n")
	out, stderr, code := f.runWithEnv(t, nil, "-F", spec, "--", "./...")
	if admissions, err := os.ReadFile(queue); err != nil || string(admissions) != "admitted\n" || stderr != "" {
		t.Errorf("admissions %q, %v, stderr %q", admissions, err, stderr)
	}
	f.unchanged(t)
	if code != 2 || strings.Count(out, "\n") != 5 {
		t.Errorf("group: %d\n%s", code, out)
	}
	for _, want := range []string{"killed: FAIL TestAdd", "fail without the mutant too: TestRed", "error: build failed", "calc.go:2 error: fails without the mutant: ", "calc.go:1 error: "} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

// An inner mut that refuses before its start says why on stdout.
func TestGroupThatDidNotStartIsExplained(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.fakeGo(t, sumsRight)
	f.graftScript(t, "while [ \"$1\" != -- ]; do shift; done\nshift\n"+
		"if [ \"$1\" = '"+mutBinary+"' ]; then echo 'graft: exec: heavy' >&2; echo 'error: graft not found in PATH'; exit 2; fi\nexec \"$@\"\n")
	if out, code := f.run(t, "--local", "-F", f.spec(t, fiveMutants), "--", "./..."); code != 2 || out != "error: the group run did not start, exit 2: error: graft not found in PATH" {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// Whatever part of the mutants the time of a group allows, the groups together run each of them once.
func TestGroupsOutOfTimeRunEachMutantOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	queue, runs := filepath.Join(f.dir, "queue"), filepath.Join(f.dir, "runs")
	f.fakeGo(t, "grep return calc.go >> '"+runs+"'; "+sumsRight)
	f.graftScript(t, "[ -n \"${GRAFT_ADMITTED-}\" ] || echo admitted >> '"+queue+"'\n"+
		"while [ \"$1\" != -- ]; do shift; done\nshift\nexport GRAFT_ADMITTED=1\nexec \"$@\"\n")
	spec := f.spec(t, fiveMutants)
	var wantRuns strings.Builder
	for _, sum := range []string{"a - b", "a + b", "b + a", "a +", "a * b"} { // the second is the run without a mutant
		wantRuns.WriteString("func Add(a, b int) int { return " + sum + " }\n")
	}
	whole := ""
	for _, c := range []struct {
		takes  string
		groups int
	}{
		{"1s", 1},
		{"4m", 3},               // two mutants begin within groupTime, the third would begin after it
		{groupTime.String(), 5}, // each group runs one mutant even so
	} {
		for _, log := range []string{queue, runs} {
			if err := os.WriteFile(log, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		out, stderr, code := f.runWithEnv(t, []string{mutantTakes + "=" + c.takes}, "--local", "-F", spec, "--", "./...")
		if whole == "" {
			whole = out
		}
		if code != 2 || stderr != "" || out != whole || strings.Count(out, "\n") != 4 {
			t.Errorf("%s: %d, stderr %q\n%s\nin one group\n%s", c.takes, code, stderr, out, whole)
		}
		admissions, err := os.ReadFile(queue)
		if err != nil {
			t.Fatal(err)
		}
		if got := bytes.Count(admissions, []byte("\n")); got != c.groups {
			t.Errorf("%s: %d groups, want %d", c.takes, got, c.groups)
		}
		got, err := os.ReadFile(runs)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != wantRuns.String() {
			t.Errorf("%s: the tests ran on\n%swant\n%s", c.takes, got, &wantRuns)
		}
		f.unchanged(t)
	}
}

// The inner mut that ran out of its time leaves the rest to the next admission.
func TestRestOfAGroupQueuesAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	log := filepath.Join(f.dir, "groups")
	f.graftScript(t, "while [ \"$1\" != --group ]; do shift; done\necho \"$2\" >> '"+log+"'\n"+
		"echo '"+groupStarted+"'\necho verdict\necho '"+groupDone+"{\"Done\":2,\"Code\":1,\"Baselines\":{\"calc.go\":{\"Text\":\"base\",\"Failures\":[{\"PackageName\":\"p\",\"TestName\":\"TestRed\"}]}},\"RedNamed\":true}'\n")
	out, code := f.run(t, "--local", "-F", f.spec(t, fiveMutants), "--", "./...")
	if code != 1 || out != "verdict\nverdict\nverdict" {
		t.Errorf("got %d %q", code, out)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var left []int
	for i, text := range strings.Fields(string(data)) {
		g, err := decodeGroup(text)
		if err != nil {
			t.Fatal(err)
		}
		left = append(left, len(g.Edits))
		if !g.Many || g.RedNamed != (i > 0) || (len(g.Baselines) == 1) != (i > 0) {
			t.Errorf("group %d: %+v", i, g)
		}
		if b := g.Baselines["calc.go"]; i > 0 && (b.Text != "base" || failureNames(b.Failures) != "TestRed (p)") {
			t.Errorf("group %d: baseline %+v", i, b)
		}
	}
	if !slices.Equal(left, []int{5, 3, 1}) {
		t.Errorf("mutants in the groups: %v", left)
	}
}

func TestJudgeStopsWhenItsTimeIsOver(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	r := runner{stdout: &out}
	missing := edit.Edit{Files: []string{filepath.Join(t.TempDir(), "none.go")}, Old: "a", New: "b", Want: 1}
	done := r.judge([]edit.Edit{missing, missing, missing}, func(done int) bool { return done < 2 })
	if done != 2 || r.exitCode() != 2 {
		t.Errorf("judged %d, exit %d, output %q", done, r.exitCode(), out.String())
	}
}

// A graft that kills the inner mut leaves the other mutants without a verdict.
func TestKilledGroupIsAnError(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	f.graftScript(t, "echo '"+groupStarted+"'\necho 'calc.go:2 killed: FAIL TestAdd'\necho 'out of memory' >&2\nexit 137\n")
	out, code := f.run(t, "--local", "-F", f.spec(t, fiveMutants), "--", "./...")
	if code != 2 || out != "calc.go:2 killed: FAIL TestAdd\nerror: the group run broke off, exit 137: out of memory" {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// graft repeats a group: here if its tests wrote into the tree on the other machine, there if they used Git. Killed halfway, the second run is
// an error whatever the first one said of its end.
func TestRepeatedGroup(t *testing.T) {
	t.Parallel()
	f := newFixture(t, goodTest)
	first := "echo '" + groupStarted + "'\necho first\necho '" + groupDone + "{\"Done\":5}'\necho '" + groupStarted + "'\n"
	f.graftScript(t, first+"echo 'out of memory' >&2\nexit 137\n")
	out, code := f.run(t, "-F", f.spec(t, fiveMutants), "--", "./...")
	const repeats = "first\ngraft repeats the group, only the verdicts below count\n"
	if code != 2 || out != repeats+"error: the group run broke off, exit 137: out of memory" {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)

	absolute := strings.ReplaceAll(fiveMutants, "calc.go", f.path)
	var groups []string
	for i, test := range []struct{ graftSays, second string }{
		{"graft: exec: repeating step via run_git because it used Git on the host: mut", "exec --heavy -- "},
		{"graft: exec: pc exited 0 and wrote files there: out.txt, running here", "exec --heavy --local -- "},
	} {
		calls := filepath.Join(f.dir, fmt.Sprint("calls", i))
		f.graftScript(t, "echo \"$*\" >> '"+calls+"'\necho '"+test.graftSays+"' >&2\n"+first+"echo '"+groupDone+"{\"Done\":3}'\n")
		if out, code := f.run(t, "-F", f.spec(t, absolute), "--", "./..."); code != 0 || out != repeats+strings.TrimSuffix(repeats, "\n") {
			t.Errorf("got %d %q", code, out)
		}
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		groups = strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(groups) != 2 || !strings.HasPrefix(groups[0], "exec --heavy -- ") || !strings.HasPrefix(groups[1], test.second) {
			t.Fatalf("after %q: %q", test.graftSays, groups)
		}
	}
	_, text, _ := strings.Cut(groups[0], groupFlag+" ")
	text, _, _ = strings.Cut(text, " ")
	g, err := decodeGroup(text)
	if err != nil {
		t.Fatal(err)
	}
	if got := g.Edits[0].Files; !slices.Equal(got, []string{"calc.go"}) { // the tree lies elsewhere on the other machine
		t.Errorf("the group names the file %q", got)
	}
}

// The mutants of a call may take more than one command holds.
func TestLongGroupIsSplit(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	long := func(n int) string {
		text := make([]byte, n)
		for i := range text {
			text[i] = byte('a' + random.IntN(26))
		}
		return "calc.go\n<<<<<<< SEARCH\na + b\n=======\na - b // " + string(text) + "\n>>>>>>> REPLACE\n"
	}
	f := newFixture(t, goodTest)
	f.fakeGo(t, sumsRight)
	log := filepath.Join(f.dir, "groups")
	f.plainGraft(t, "[ \"$1\" = go ] || echo group >> '"+log+"'")
	out, code := f.run(t, "-F", f.spec(t, long(80_000)+long(80_000)+long(10)), "--", "./...")
	groups, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || strings.Count(out, "killed: ") != 3 || string(groups) != "group\ngroup\n" {
		t.Errorf("got %d %q in %q", code, out, groups)
	}
	if out, code := f.run(t, "-F", f.spec(t, long(200_000)), "--", "./..."); code != 2 || out != "error: calc.go: the mutant is too long for one command" {
		t.Errorf("got %d %q", code, out)
	}
}

func TestGroupTimeLeavesTheRestAfterOneMutant(t *testing.T) {
	t.Parallel()
	if !groupCanContinue(0, groupTime) {
		t.Fatal("group stopped before starting its first mutant")
	}
	if groupCanContinue(1, groupTime) {
		t.Fatal("group started another mutant after its time")
	}
	if !groupCanContinue(1, groupTime-time.Nanosecond) {
		t.Fatal("group stopped before its time")
	}
}
