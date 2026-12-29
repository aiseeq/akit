package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

func (r gateRepo) head(t *testing.T) string {
	t.Helper()
	head, err := cleanHead(r.root)
	if err != nil || head == "" {
		t.Fatalf("head of a clean tree: %q, %v", head, err)
	}
	return head
}

// journalPath is the file the graft of the test prints as its journal.
func (r gateRepo) journalPath() string {
	return filepath.Join(filepath.Dir(r.root), "journal")
}

// journal appends records to graft's journal.
func (r gateRepo) journal(t *testing.T, records ...gateRecord) {
	t.Helper()
	path := r.journalPath()
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, g := range records {
		line, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		old = append(append(old, line...), '\n')
	}
	writeTestFile(t, path, string(old))
}

// gateOf is the record of a green gate graft merge ran on the commit.
func gateOf(commit string) gateRecord {
	return gateRecord{Time: time.Now(), Kind: "task", Task: "gate", Top: "merge", Commit: commit, Run: "r"}
}

func TestDoneCountsGreenGate(t *testing.T) {
	for _, c := range []struct{ kind, top, want string }{
		{"task", "merge", "graft merge"},
		{"task", "install", "graft install"},
		{"task", "release", "graft release"},
		{"task", "deploy", "graft deploy"},
		{"task", "gate", "graft gate"},
		{"cache-hit", "", "graft gate"},
	} {
		t.Run(c.kind+" "+c.top, func(t *testing.T) {
			r := newGateRepo(t, gateTicket, "exit 1\n")
			g := gateOf(r.head(t))
			g.Kind, g.Top = c.kind, c.top
			r.journal(t, gateRecord{Time: g.Time, Kind: "task", Task: "lint", In: "gate", Top: c.top, Run: g.Run}, g)
			// Ticket files change all the time and do not bring the gate back, committed or not.
			r.commitFile(t, "docs/tasks/20200101-1300-LOW-other.md", "# Other\n")
			writeTestFile(t, filepath.Join(r.dir, "20200101-1400-LOW-new.md"), "# New\n")
			code, stderr, body := r.done(t, options{})
			if code != 0 || !strings.Contains(body, "Статус: готово") || r.gateCalls(t) != "" {
				t.Fatalf("checked code: code=%d stderr=%q calls=%q body=%q", code, stderr, r.gateCalls(t), body)
			}
			want := fmt.Sprintf("synthetic check; graft gate: зачтён %s, %s, %s", c.want, g.Commit[:8], g.Time.Format("2006-01-02 15:04"))
			if !strings.Contains(body, want) {
				t.Fatalf("done line lacks %q: %s", want, body)
			}
		})
	}
}

// Code that no full green gate has covered brings the gate back, and a red one keeps the ticket open.
func TestDoneGatesCodePastTheCheck(t *testing.T) {
	record := func(change func(*gateRecord)) func(*testing.T, gateRepo) {
		return func(t *testing.T, r gateRepo) {
			g := gateOf(r.head(t))
			change(&g)
			r.journal(t, g)
		}
	}
	green := record(func(*gateRecord) {})
	for _, c := range []struct {
		name string
		prep func(*testing.T, gateRepo)
	}{
		{"no gate", func(*testing.T, gateRepo) {}},
		{"red gate", record(func(g *gateRecord) { g.Exit = 1 })},
		{"interrupted gate", record(func(g *gateRecord) { g.Exit = -1 })},
		{"gate without a commit", record(func(g *gateRecord) { g.Commit = "" })},
		{"step of a gate", record(func(g *gateRecord) { g.Kind = "step" })},
		{"another task", record(func(g *gateRecord) { g.Task, g.Top = "test", "gate" })},
		{"commit that is not here", record(func(g *gateRecord) { g.Commit = strings.Repeat("a", len(g.Commit)) })},
		{"gate over a failed advisory task", func(t *testing.T, r gateRepo) {
			g := gateOf(r.head(t))
			r.journal(t, gateRecord{Time: g.Time, Kind: "task", Task: "lint", In: "gate", Top: "merge", Exit: 1, Run: g.Run}, g)
		}},
		{"merge that failed after its gate", func(t *testing.T, r gateRepo) {
			g := gateOf(r.head(t))
			r.journal(t, g, gateRecord{Time: g.Time.Add(time.Second), Kind: "command", Top: "merge", Exit: 1, Run: g.Run})
		}},
		{"failure of the run far after its gate", func(t *testing.T, r gateRepo) {
			g := gateOf(r.head(t))
			r.journal(t, g)
			r.journal(t, gateRecord{Time: g.Time.Add(time.Second), Kind: "command", Top: "merge", Exit: 1, Run: g.Run})
		}},
		{"red gate after the green one", func(t *testing.T, r gateRepo) {
			g := gateOf(r.head(t))
			red := g
			red.Time, red.Exit, red.Run = g.Time.Add(time.Second), 1, "red"
			r.journal(t, g)
			r.journal(t, red)
		}},
		{"red gate on the same code, another commit", func(t *testing.T, r gateRepo) {
			g := gateOf(r.head(t))
			r.commitFile(t, "docs/tasks/20200101-1300-LOW-other.md", "# Other\n")
			red := gateOf(r.head(t))
			red.Time, red.Exit, red.Run = g.Time.Add(time.Second), 1, "red"
			r.journal(t, g, red)
		}},
		{"gate of other code", func(t *testing.T, r gateRepo) {
			green(t, r)
			r.commitFile(t, "b.go", "package main\n")
		}},
		{"code moved into the ticket folder", func(t *testing.T, r gateRepo) {
			green(t, r)
			gitTest(t, r.root, "mv", "main.go", "docs/tasks/main.go")
			gitTest(t, r.root, "commit", "-qm", "move")
		}},
		{"uncommitted edit", func(t *testing.T, r gateRepo) {
			green(t, r)
			writeTestFile(t, filepath.Join(r.root, "main.go"), "package main\n\nfunc main() {}\n")
		}},
		{"new file", func(t *testing.T, r gateRepo) {
			green(t, r)
			writeTestFile(t, filepath.Join(r.root, "b.go"), "package main\n")
		}},
		{"gate past the age limit", record(func(g *gateRecord) { g.Time = g.Time.Add(-passAge) })},
		{"direct commit after done's own gate", func(t *testing.T, r gateRepo) {
			if err := writeGatePass(r.root, r.head(t)); err != nil {
				t.Fatal(err)
			}
			if passed, err := passedCheck(r.root); err != nil || passed == "" {
				t.Fatalf("own gate does not count: %q, %v", passed, err)
			}
			r.commitFile(t, "b.go", "package main\n")
		}},
		{"done's own gate and a red one after it, both past the age limit", func(t *testing.T, r gateRepo) {
			old := gateOf(r.head(t))
			old.Time = old.Time.Add(-passAge - 4*time.Hour)
			path, err := gatePassPath(r.root)
			if err != nil {
				t.Fatal(err)
			}
			line, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, path, string(line)+"\n")
			old.Time, old.Exit = old.Time.Add(3*time.Hour), 1
			r.journal(t, old)
		}},
		{"red gate after done's own", func(t *testing.T, r gateRepo) {
			if err := writeGatePass(r.root, r.head(t)); err != nil {
				t.Fatal(err)
			}
			record(func(g *gateRecord) { g.Exit = 1 })(t, r)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newGateRepo(t, gateTicket, "exit 1\n")
			c.prep(t, r)
			code, stderr, body := r.done(t, options{})
			if code == 0 || r.gateCalls(t) == "" || strings.Contains(body, "Статус: готово") {
				t.Fatalf("unchecked code closed the ticket: code=%d stderr=%q calls=%q body=%q", code, stderr, r.gateCalls(t), body)
			}
			if strings.Contains(stderr, "cannot tell") {
				t.Fatalf("a gate that does not count is reported as an error: %q", stderr)
			}
		})
	}
}

func TestPassedCheckFindsTheGate(t *testing.T) {
	for _, c := range []struct {
		name string
		prep func(*testing.T, gateRepo, gateRecord)
	}{
		{"among gates of other projects and torn lines", func(t *testing.T, r gateRepo, g gateRecord) {
			other := g
			other.Commit, other.Exit, other.Run = strings.Repeat("b", len(g.Commit)), 1, "other"
			r.journal(t, other, g, other)
			path := r.journalPath()
			writeTestFile(t, path, `{"task":"gate","commit":"`+"\n"+read(t, path)+`{"task":"gate",`)
		}},
		{"almost as old as the limit", func(t *testing.T, r gateRepo, g gateRecord) {
			g.Time = g.Time.Add(time.Minute - passAge)
			r.journal(t, g)
		}},
		{"green again after a red one", func(t *testing.T, r gateRepo, g gateRecord) {
			red := g
			red.Exit, red.Run = 1, "red"
			r.journal(t, red, g)
		}},
		{"done's own after a red one", func(t *testing.T, r gateRepo, g gateRecord) {
			g.Exit = 1
			r.journal(t, g)
			if err := writeGatePass(r.root, g.Commit); err != nil {
				t.Fatal(err)
			}
		}},
		{"beside a failed task of another run", func(t *testing.T, r gateRepo, g gateRecord) {
			r.journal(t, gateRecord{Kind: "task", Task: "lint", In: "gate", Exit: 1, Run: "other"}, g)
		}},
		{"on a commit rewritten with the same code", func(t *testing.T, r gateRepo, g gateRecord) {
			r.journal(t, g)
			gitTest(t, r.root, "commit", "-q", "--amend", "-m", "another message")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newGateRepo(t, gateTicket, "exit 1\n")
			c.prep(t, r, gateOf(r.head(t)))
			if passed, err := passedCheck(r.root); err != nil || passed == "" {
				t.Fatalf("the green gate is not counted: %q, %v", passed, err)
			}
		})
	}
}

// Without graft's journal nothing is known about the code, so the gate runs.
func TestDoneGatesWithoutTheJournal(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	r.journal(t, gateOf(r.head(t)))
	bin, err := exec.LookPath("graft")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, bin, strings.Replace(read(t, bin), "exit 0;; esac", "echo 'graft: no journal' >&2; exit 1;; esac", 1))
	code, stderr, body := r.done(t, options{})
	if code != 0 || !strings.Contains(body, "graft gate: ok, ") || !strings.Contains(stderr, "graft: no journal") {
		t.Fatalf("no journal: code=%d stderr=%q body=%s", code, stderr, body)
	}
}

// A commit made while done's gate runs is not what the gate has checked.
func TestDoneForgetsGateOfMovedHead(t *testing.T) {
	r := newGateRepo(t, gateTicket, "echo 'package main' >late.go && git add late.go && git commit -qm late\n")
	if code, stderr, _ := r.done(t, options{}); code != 0 {
		t.Fatalf("done: code=%d stderr=%q", code, stderr)
	}
	path, err := gatePassPath(r.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the gate of a moved HEAD is kept: %v", err)
	}
}

// One gate of done serves the tickets closed after it on the same code, also when graft has named no commit for it.
func TestDoneCountsItsOwnGate(t *testing.T) {
	r := newGateRepo(t, gateTicket, "exit 0\n")
	reopen := func() { writeTestFile(t, r.path, gateTicket) }
	for i, want := range []string{"graft gate: ok, ", "graft gate: зачтён graft gate, "} {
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
