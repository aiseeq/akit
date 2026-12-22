package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// commitFile commits one file straight to the current branch.
func (r gateRepo) commitFile(t *testing.T, name, text string) {
	t.Helper()
	writeTestFile(t, filepath.Join(r.root, name), text)
	gitTest(t, r.root, "add", "-A")
	gitTest(t, r.root, "commit", "-qm", "change "+name)
}

// graftMerge is a run of graft merge as its records in graft's stats show it.
type graftMerge struct {
	gateRun string        // the run of the green gate, "" when there was none
	exit    int           // of the command
	project string        // the project of the command, the test's own when empty
	gate    time.Duration // from the trunk's move to the end of the gate
	end     time.Duration // from the trunk's move to the end of the command
}

var greenGraftMerge = graftMerge{gateRun: "r", end: time.Second}

// move brings the trunk to a new commit with the file name, made on a branch, as graft merge does.
func (r gateRepo) move(t *testing.T, name string) (string, time.Time) {
	t.Helper()
	gitTest(t, r.root, "switch", "-qc", "w/"+name)
	r.commitFile(t, name, "package main\n")
	commit, err := cleanHead(r.root)
	if err != nil || commit == "" {
		t.Fatalf("head of the branch: %q, %v", commit, err)
	}
	gitTest(t, r.root, "switch", "-q", "main")
	gitTest(t, r.root, "merge", "-q", "--ff-only", commit)
	tips, err := formerTips(r.root)
	if err != nil {
		t.Fatal(err)
	}
	return commit, tips[0].at
}

// merge moves the trunk and writes the records of the graft merge that did it. The moves before it are put a minute
// back: the reflog keeps whole seconds, and the test makes them all in one.
func (r gateRepo) merge(t *testing.T, name string, m graftMerge) string {
	t.Helper()
	commit, at := r.move(t, name)
	r.ageReflog(t)
	if m.project == "" {
		m.project = r.root
	}
	stats := ""
	if m.gateRun != "" {
		stats = fmt.Sprintf(`{"time":%q,"kind":"task","project":"/tmp/graft-merge-1/proj","task":"gate","top":"merge","exit":0,"run":%q}`+"\n",
			at.Add(m.gate).Format(time.RFC3339Nano), m.gateRun)
	}
	stats += fmt.Sprintf(`{"time":%q,"kind":"command","command":"-C %s merge w/%s","project":%q,"task":"","top":"merge w/%s","wall_s":60,"exit":%d,"run":"r"}`+"\n",
		at.Add(m.end).Format(time.RFC3339Nano), m.project, name, m.project, name, m.exit)
	cache := filepath.Join(filepath.Dir(r.root), "cache")
	t.Setenv("XDG_CACHE_HOME", cache)
	writeTestFile(t, filepath.Join(cache, "graft", "stats.jsonl"), stats)
	return commit
}

var reflogTimeRE = regexp.MustCompile(`> (\d+) `)

// ageReflog puts every move of HEAD but the last a minute back.
func (r gateRepo) ageReflog(t *testing.T) {
	t.Helper()
	path := filepath.Join(r.root, ".git", "logs", "HEAD")
	lines := strings.SplitAfter(read(t, path), "\n")
	for i := range lines[:len(lines)-2] {
		lines[i] = reflogTimeRE.ReplaceAllStringFunc(lines[i], func(s string) string {
			seconds, err := strconv.ParseInt(strings.Trim(s, "> "), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("> %d ", seconds-60)
		})
	}
	writeTestFile(t, path, strings.Join(lines, ""))
}

func TestDoneCountsGraftMerge(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 1\n")
	commit := r.merge(t, "a.go", greenGraftMerge)
	// Ticket files change all the time and do not bring the gate back, committed or not.
	r.commitFile(t, "docs/tasks/20200101-1300-LOW-other.md", "# Other\n")
	writeTestFile(t, filepath.Join(r.dir, "20200101-1400-LOW-new.md"), "# New\n")
	code, stderr, body := r.done(t, options{})
	if code != 0 || !strings.Contains(body, "Статус: готово") || r.gateCalls(t) != "" {
		t.Fatalf("code that graft merge has checked: code=%d stderr=%q calls=%q body=%q", code, stderr, r.gateCalls(t), body)
	}
	if want := "synthetic check; graft gate: зачтён graft merge, " + commit[:8] + ", "; !strings.Contains(body, want) {
		t.Fatalf("done line lacks %q: %s", want, body)
	}
}

func TestDoneCountsGraftMergeFromRotatedStats(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 1\n")
	r.merge(t, "a.go", greenGraftMerge)
	stats := filepath.Join(filepath.Dir(r.root), "cache", "graft", "stats.jsonl")
	if err := os.Rename(stats, stats+".2"); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute).Format(time.RFC3339Nano)
	for _, name := range []string{stats, stats + ".1"} {
		writeTestFile(t, name, fmt.Sprintf(`{"time":%q,"kind":"command","command":"gate","project":"/other","top":"gate","exit":0,"run":"z"}`+"\n", later))
	}
	if code, stderr, _ := r.done(t, options{}); code != 0 || r.gateCalls(t) != "" {
		t.Fatalf("merge in a rotated file is not found: code=%d stderr=%q calls=%q", code, stderr, r.gateCalls(t))
	}
}

// Code that no check has covered brings the gate back, and a red one keeps the ticket open.
func TestDoneGatesCodePastTheCheck(t *testing.T) {
	for _, c := range []struct {
		name string
		prep func(*testing.T, gateRepo)
	}{
		{"direct commit", func(t *testing.T, r gateRepo) { r.commitFile(t, "b.go", "package main\n") }},
		{"commit after the merge", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", greenGraftMerge)
			r.commitFile(t, "b.go", "package main\n")
		}},
		{"uncommitted edit after the merge", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", greenGraftMerge)
			writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
		}},
		{"new file after the merge", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", greenGraftMerge)
			writeTestFile(t, filepath.Join(r.root, "b.go"), "package main\n")
		}},
		{"graft merge without a gate", func(t *testing.T, r gateRepo) { r.merge(t, "a.go", graftMerge{end: time.Second}) }},
		{"gate of another run", func(t *testing.T, r gateRepo) { r.merge(t, "a.go", graftMerge{gateRun: "other", end: time.Second}) }},
		{"failed graft merge", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", graftMerge{gateRun: "r", exit: 1, end: time.Second})
		}},
		{"graft merge of another project", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", graftMerge{gateRun: "r", project: "/other", end: time.Second})
		}},
		{"trunk moved by hand before the gate ended", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", graftMerge{gateRun: "r", gate: 2 * time.Second, end: 3 * time.Second})
		}},
		{"trunk moved by hand after the command", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", graftMerge{gateRun: "r", gate: -9 * time.Second, end: -5 * time.Second})
		}},
		{"second move before the command ended", func(t *testing.T, r gateRepo) {
			r.move(t, "a.go")
			// Both moves are after the gate: the first is the checked one.
			r.merge(t, "b.go", graftMerge{gateRun: "r", gate: -90 * time.Second, end: time.Second})
		}},
		{"direct commit after done's own gate", func(t *testing.T, r gateRepo) {
			head, err := cleanHead(r.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeGatePass(r.root, head, time.Now()); err != nil {
				t.Fatal(err)
			}
			if passed, err := passedCheck(r.root); err != nil || passed == "" {
				t.Fatalf("own gate does not count: %q, %v", passed, err)
			}
			r.commitFile(t, "b.go", "package main\n")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newGateRepo(t, gateTicket, "exit 1\n")
			c.prep(t, r)
			code, stderr, body := r.done(t, options{})
			if code == 0 || r.gateCalls(t) == "" || strings.Contains(body, "Статус: готово") {
				t.Fatalf("unchecked code closed the ticket: code=%d stderr=%q calls=%q body=%q", code, stderr, r.gateCalls(t), body)
			}
		})
	}
}

// A commit made while done's gate runs is not what the gate has checked.
func TestDoneForgetsGateOfMovedHead(t *testing.T) {
	r := newGateRepo(t, gateTicket, "echo 'package main' >late.go && git add late.go && git commit -qm late\n")
	if code, stderr, _ := r.done(t, options{}); code != 0 {
		t.Fatalf("done: code=%d stderr=%q", code, stderr)
	}
	if passed, err := passedCheck(r.root); err != nil || passed != "" {
		t.Fatalf("the gate of a moved HEAD counts: %q, %v", passed, err)
	}
	if pass, err := readGatePass(r.root); err != nil || pass.Commit != "" {
		t.Fatalf("the gate of a moved HEAD is kept: %+v, %v", pass, err)
	}
}

// The reflog keeps whole seconds: a move in the second the gate ended may be the merge's own, so the next one does not
// count.
func TestMergeGateCountsWholeSeconds(t *testing.T) {
	at := func(seconds float64) time.Time {
		return time.Unix(1000, 0).Add(time.Duration(seconds * float64(time.Second)))
	}
	ok := 0
	for _, c := range []struct {
		name string
		move trunkMove
		want bool
	}{
		{"first move, in the second of the gate's end", trunkMove{at: at(0), before: at(-1)}, true},
		{"first move of the reflog", trunkMove{at: at(1)}, true},
		{"move after one in the second of the gate's end", trunkMove{at: at(1), before: at(0)}, false},
	} {
		gates := mergeGates{}
		if gates.made(graftRun{Time: at(0.7), Kind: "task", Task: "gate", Top: "merge", Exit: &ok, Run: "r"}, "/p", c.move) {
			t.Fatalf("%s: the gate alone counts as the merge", c.name)
		}
		if got := gates.made(graftRun{Time: at(2), Kind: "command", Project: "/p", Exit: &ok, Run: "r"}, "/p", c.move); got != c.want {
			t.Errorf("%s: counted %v, want %v", c.name, got, c.want)
		}
	}
}

// One gate of done serves the tickets closed after it on the same code.
func TestDoneCountsItsOwnGate(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	reopen := func() { writeTestFile(t, r.path, gateTicket) }
	for i, want := range []string{"graft gate: ok, ", "graft gate: зачтён гейт прошлого tk done, "} {
		reopen()
		if code, stderr, body := r.done(t, options{}); code != 0 || !strings.Contains(body, want) {
			t.Fatalf("done %d: code=%d stderr=%q, want %q in %s", i+1, code, stderr, want, body)
		}
	}
	if calls := strings.Count(r.gateCalls(t), "\n"); calls != 1 {
		t.Fatalf("graft gate ran %d times for two tickets on the same code, want 1", calls)
	}
	reopen()
	writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
	if code, stderr, body := r.done(t, options{}); code != 0 || !strings.Contains(body, "graft gate: ok, ") {
		t.Fatalf("edited code: code=%d stderr=%q body=%s", code, stderr, body)
	}
	// The gate above passed on the edit, not on the commit: with the edit gone the earlier pass still holds.
	reopen()
	gitTest(t, r.root, "checkout", "-q", "main.go")
	if code, stderr, _ := r.done(t, options{}); code != 0 || strings.Count(r.gateCalls(t), "\n") != 2 {
		t.Fatalf("edit taken back: code=%d stderr=%q calls=%q", code, stderr, r.gateCalls(t))
	}
}
