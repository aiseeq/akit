package main

import (
	"bytes"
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

func TestGroupQueuesOnceWithTheVerdictsOfSingleRuns(t *testing.T) {
	red := "func TestRed(t *testing.T){t.Fatal(\"red without a mutant too\")}\n"
	f := newFixture(t, goodTest+red)
	spec := f.spec(t, fiveMutants)
	queue := filepath.Join(f.dir, "queue")
	count := "[ -n \"${GRAFT_ADMITTED-}\" ] || echo admitted >> '" + queue + "'\nwhile [ \"$1\" != -- ]; do shift; done\nshift\n"
	run := func(script string, flags ...string) (string, string, int, int) {
		t.Helper()
		if err := os.WriteFile(queue, nil, 0600); err != nil {
			t.Fatal(err)
		}
		f.graftScript(t, count+script)
		out, stderr, code := f.runWithEnv(t, nil, append(flags, "-F", spec, "--", "./...")...)
		admissions, err := os.ReadFile(queue)
		if err != nil {
			t.Fatal(err)
		}
		f.unchanged(t)
		return out, stderr, code, bytes.Count(admissions, []byte("\n"))
	}
	out, stderr, code, admissions := run("export GRAFT_ADMITTED=1\nexec \"$@\"\n")
	if admissions != 1 || stderr != "" {
		t.Errorf("a group took %d admissions, stderr %q", admissions, stderr)
	}
	// The mut found by its name knows no groups.
	oldMut := "if [ \"$1\" = '" + mutBinary + "' ]; then echo 'mut: unknown flag --group' >&2; exit 2; fi\nexec \"$@\"\n"
	single, stderr, singleCode, admissions := run(oldMut)
	if admissions != 6 || !strings.Contains(stderr, "no group run (exit 2: mut: unknown flag --group)") {
		t.Errorf("one by one: %d admissions, stderr %q", admissions, stderr)
	}
	if out != single || code != singleCode || code != 2 {
		t.Errorf("group: %d\n%s\none by one: %d\n%s", code, out, singleCode, single)
	}
	for _, want := range []string{"killed: FAIL TestAdd", "fail without the mutant too: TestRed", "error: build failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

// An inner mut that refuses before its start says why on stdout.
func TestGroupThatDidNotStartIsExplained(t *testing.T) {
	f := newFixture(t, goodTest)
	f.fakeGo(t, sumsRight)
	f.graftScript(t, "while [ \"$1\" != -- ]; do shift; done\nshift\n"+
		"if [ \"$1\" = '"+mutBinary+"' ]; then echo 'graft: exec: heavy' >&2; echo 'error: graft not found in PATH'; exit 2; fi\nexec \"$@\"\n")
	_, stderr, _ := f.runWithEnv(t, nil, "--local", "-F", f.spec(t, fiveMutants), "--", "./...")
	if !strings.Contains(stderr, "no group run (exit 2: error: graft not found in PATH)") {
		t.Errorf("stderr %q", stderr)
	}
	f.unchanged(t)
}

// Whatever part of the mutants the time of a group allows, the groups together run each of them once.
func TestGroupsOutOfTimeRunEachMutantOnce(t *testing.T) {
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
	f := newFixture(t, goodTest)
	log := filepath.Join(f.dir, "groups")
	f.graftScript(t, "while [ \"$1\" != --group ]; do shift; done\necho \"$2\" >> '"+log+"'\n"+
		"echo '"+groupStarted+"'\necho verdict\necho '"+groupDone+"{\"Done\":2,\"Code\":1,\"Baseline\":{\"Text\":\"base\",\"Failures\":[{\"PackageName\":\"p\",\"TestName\":\"TestRed\"}]},\"RedNamed\":true}'\n")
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
		if !g.Many || g.RedNamed != (i > 0) || (g.Baseline != nil) != (i > 0) {
			t.Errorf("group %d: %+v", i, g)
		}
		if i > 0 && (g.Baseline.Text != "base" || failureNames(g.Baseline.Failures) != "TestRed (p)") {
			t.Errorf("group %d: baseline %+v", i, g.Baseline)
		}
	}
	if !slices.Equal(left, []int{5, 3, 1}) {
		t.Errorf("mutants in the groups: %v", left)
	}
}

func TestJudgeStopsWhenItsTimeIsOver(t *testing.T) {
	var out bytes.Buffer
	r := runner{stdout: &out}
	missing := edit.Edit{Files: []string{filepath.Join(t.TempDir(), "none.go")}, Old: "a", New: "b", Want: 1}
	done := r.judge([]edit.Edit{missing, missing, missing}, func(done int) bool { return done < 2 })
	if done != 2 || r.exitCode() != 2 {
		t.Errorf("judged %d, exit %d, output %q", done, r.exitCode(), out.String())
	}
}

// A graft that kills the inner mut leaves the mutant in the file.
func TestKilledGroupRestoresTheFile(t *testing.T) {
	f := newFixture(t, goodTest)
	f.graftScript(t, "echo '"+groupStarted+"'\necho '"+groupMutant+"0'\necho 'calc.go:2 killed: FAIL TestAdd'\necho '"+groupMutant+"4'\n"+
		"sed -i 's/a + b/a * b/' calc.go\necho 'out of memory' >&2\nexit 137\n")
	out, code := f.run(t, "--local", "-F", f.spec(t, fiveMutants), "--", "./...")
	if code != 2 || out != "calc.go:2 killed: FAIL TestAdd\nerror: the group run broke off, exit 137: out of memory" {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)
}

// graft repeats here a group whose tests wrote into the tree on the other machine. Killed halfway, the second run
// leaves its mutant in the file whatever the first one said of its end.
func TestRepeatedGroupRestoresTheFile(t *testing.T) {
	f := newFixture(t, goodTest)
	first := "echo '" + groupStarted + "'\necho '" + groupMutant + "0'\necho first\necho '" + groupDone + "{\"Done\":5}'\necho '" + groupStarted + "'\n"
	f.graftScript(t, first+"echo '"+groupMutant+"4'\nsed -i 's/a + b/a * b/' calc.go\necho 'out of memory' >&2\nexit 137\n")
	out, code := f.run(t, "-F", f.spec(t, fiveMutants), "--", "./...")
	const repeats = "first\ngraft repeats the group on this machine, its verdicts count\n"
	if code != 2 || out != repeats+"error: the group run broke off, exit 137: out of memory" {
		t.Errorf("got %d %q", code, out)
	}
	f.unchanged(t)

	calls := filepath.Join(f.dir, "calls")
	f.graftScript(t, "echo \"$*\" >> '"+calls+"'\n"+first+"echo '"+groupDone+"{\"Done\":3}'\n")
	absolute := strings.ReplaceAll(fiveMutants, "calc.go", f.path)
	if out, code := f.run(t, "-F", f.spec(t, absolute), "--", "./..."); code != 0 || out != repeats+strings.TrimSuffix(repeats, "\n") {
		t.Errorf("got %d %q", code, out)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	groups := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(groups) != 2 || strings.Contains(groups[0], "--local") || !strings.HasPrefix(groups[1], "exec --heavy --local -- ") {
		t.Fatalf("the rest of a repeated group stays here: %q", groups)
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

// Someone changed the file besides the mutant: mut leaves it, says so, and gives a copy of the original. The text of
// another mutant is someone's edit too.
func TestKilledGroupTellsOfAForeignEdit(t *testing.T) {
	for name, script := range map[string]string{
		"besides the mutant": "echo '" + groupMutant + "4'\nsed -i 's/a + b/a * b/' calc.go\necho '// theirs' >> calc.go\n",
		"as another mutant":  "echo '" + groupMutant + "0'\nsed -i 's/a + b/a * b/' calc.go\n",
	} {
		t.Run(name, func(t *testing.T) { killedAfterForeignEdit(t, script) })
	}
}

func killedAfterForeignEdit(t *testing.T, script string) {
	f := newFixture(t, goodTest)
	f.graftScript(t, "echo '"+groupStarted+"'\n"+script+"exit 137\n")
	out, code := f.run(t, "--local", "-F", f.spec(t, fiveMutants), "--", "./...")
	_, rest, told := strings.Cut(out, "calc.go changed during the run, not restored: ")
	if code != 2 || !told {
		t.Fatalf("got %d %q", code, out)
	}
	copyPath, _, _ := strings.Cut(rest, ";")
	if saved, err := os.ReadFile(copyPath); err != nil || !bytes.Equal(saved, f.original) {
		t.Errorf("copy %s: %q, %v", copyPath, saved, err)
	}
	if now, err := os.ReadFile(f.path); err != nil || !strings.Contains(string(now), "a * b") {
		t.Errorf("the file holds %q, %v", now, err)
	}
}

// The inner mut came to its end and restored the file; what is there now is the caller's, a mutant's text or not.
func TestEndedGroupLeavesTheFileAlone(t *testing.T) {
	f := newFixture(t, goodTest)
	f.graftScript(t, "echo '"+groupStarted+"'\necho '"+groupMutant+"4'\nsed -i 's/a + b/a * b/' calc.go\necho '"+groupDone+"{\"Done\":5}'\n")
	if out, code := f.run(t, "--local", "-F", f.spec(t, fiveMutants), "--", "./..."); code != 0 || out != "" {
		t.Errorf("got %d %q", code, out)
	}
	if now, err := os.ReadFile(f.path); err != nil || !strings.Contains(string(now), "a * b") {
		t.Errorf("the file holds %q, %v", now, err)
	}
}

func TestGroupTimeLeavesTheRestAfterOneMutant(t *testing.T) {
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
