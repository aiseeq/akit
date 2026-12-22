package main

import (
	"fmt"
	"os"
	"path/filepath"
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

// merge moves the trunk to a commit made on a branch the way graft merge does, and writes the rows graft leaves in
// its stats: the gate of the run, when gated, and the command itself with the exit code.
func (r gateRepo) merge(t *testing.T, name string, gated bool, exit int) string {
	t.Helper()
	cache := filepath.Join(filepath.Dir(r.root), "cache")
	t.Setenv("XDG_CACHE_HOME", cache)
	gitTest(t, r.root, "switch", "-qc", "w/"+name)
	r.commitFile(t, name, "package main\n")
	commit, err := cleanHead(r.root)
	if err != nil || commit == "" {
		t.Fatalf("head of the branch: %q, %v", commit, err)
	}
	gitTest(t, r.root, "switch", "-q", "main")
	stats := ""
	if gated {
		stats = fmt.Sprintf(`{"time":%q,"kind":"task","project":"/tmp/graft-merge-1/proj","task":"gate","top":"merge","exit":0,"run":"r-%s"}`+"\n",
			time.Now().Format(time.RFC3339Nano), name)
	}
	gitTest(t, r.root, "merge", "-q", "--ff-only", commit)
	stats += fmt.Sprintf(`{"time":%q,"kind":"command","command":"-C %s merge w/%s","project":%q,"task":"","top":"merge w/%s","wall_s":60,"exit":%d,"run":"r-%s"}`+"\n",
		time.Now().Format(time.RFC3339Nano), r.root, name, r.root, name, exit, name)
	path := filepath.Join(cache, "graft", "stats.jsonl")
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	writeTestFile(t, path, string(old)+stats)
	return commit
}

func TestDoneCountsGraftMerge(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 1\n")
	commit := r.merge(t, "a.go", true, 0)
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
	r.merge(t, "a.go", true, 0)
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
			r.merge(t, "a.go", true, 0)
			r.commitFile(t, "b.go", "package main\n")
		}},
		{"uncommitted edit after the merge", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", true, 0)
			writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
		}},
		{"new file after the merge", func(t *testing.T, r gateRepo) {
			r.merge(t, "a.go", true, 0)
			writeTestFile(t, filepath.Join(r.root, "b.go"), "package main\n")
		}},
		{"trunk moved by hand while a graft merge finds nothing to do", func(t *testing.T, r gateRepo) { r.merge(t, "a.go", false, 0) }},
		{"failed graft merge", func(t *testing.T, r gateRepo) { r.merge(t, "a.go", true, 1) }},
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
