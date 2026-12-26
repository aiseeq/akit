package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakePairs answers what the build of the index of pairs asks; as it is, the index is built.
type fakePairs struct {
	unbuilt bool
	lacking []string // weeks with a part without the index, the newest first
	empty   []string // of them those whose lines have no pairs: they stay
	running string   // the week that is built
	reason  string   // why the build fails
	broken  bool     // the server refuses every statement
	log     []string
}

func (p *fakePairs) answer(w io.Writer, q string) bool {
	const build, comment = "ALTER TABLE tq.event_lines MATERIALIZE INDEX pair IN PARTITION ID '", "ALTER TABLE tq.event_lines MODIFY COMMENT "
	ours := []string{"SELECT comment = ", "SELECT mutation_id, latest_fail_reason FROM system.mutations ", "KILL MUTATION ", "SELECT DISTINCT partition_id FROM system.parts ", build, comment}
	i := slices.IndexFunc(ours, func(prefix string) bool { return strings.HasPrefix(q, prefix) })
	if i < 0 {
		return false
	}
	if p.broken {
		http.Error(w.(http.ResponseWriter), "Code: 999. refused", http.StatusInternalServerError)
		return true
	}
	switch i {
	case 0:
		fmt.Fprintln(w, map[bool]string{true: "0", false: "1"}[p.unbuilt])
	case 1:
		if p.running != "" {
			fmt.Fprintln(w, escapeRow([]string{"mutation_7.txt", p.reason}))
		}
	case 2:
		p.log = append(p.log, "kill "+p.running)
		p.running = ""
	case 3:
		for _, week := range p.lacking {
			fmt.Fprintln(w, week)
		}
	case 4:
		p.running = strings.TrimSuffix(strings.TrimPrefix(q, build), "'")
		p.log = append(p.log, "build "+p.running)
	case 5:
		p.unbuilt = false
		p.log = append(p.log, "built")
	}
	return true
}

// finish ends the build of the week.
func (p *fakePairs) finish() {
	if !slices.Contains(p.empty, p.running) {
		p.lacking = slices.DeleteFunc(p.lacking, func(week string) bool { return week == p.running })
	}
	p.running = ""
}

func pairLoader(t *testing.T, p fakePairs) (*fakeCH, *loader, func(d time.Duration)) {
	f, srv := newFake(t)
	f.pairs = p
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	l := newLoader(config{db: "tq", home: t.TempDir()}, srv, make(chan struct{}), io.Discard, &status{})
	l.now = func() time.Time { return now }
	return f, l, func(d time.Duration) { now = now.Add(d); l.buildPairs() }
}

func TestBuildPairs(t *testing.T) {
	f, l, pass := pairLoader(t, fakePairs{unbuilt: true, lacking: []string{"20261221", "20261214", "20261207"}, empty: []string{"20261214"}})
	for range 3 {
		pass(pairPoll)
		if len(f.pairs.log) == 0 || f.pairs.running == "" {
			t.Fatalf("no build began: %v", f.pairs.log)
		}
		before := len(f.pairs.log)
		pass(pairPoll) // it runs
		if len(f.pairs.log) != before {
			t.Fatalf("two builds at a time: %v", f.pairs.log)
		}
		f.pairs.finish()
	}
	pass(pairPoll)
	if want := []string{"build 20261221", "build 20261214", "build 20261207", "built"}; !slices.Equal(f.pairs.log, want) {
		t.Fatalf("got %v, want %v", f.pairs.log, want)
	}
	asked := len(f.statements)
	pass(time.Hour)
	l.stopPairs()
	if len(f.statements) != asked {
		t.Errorf("a loader asks of an index that is built: %q", f.statements[asked:])
	}
}

func TestBuildPairsStopsForDelete(t *testing.T) {
	f, l, pass := pairLoader(t, fakePairs{unbuilt: true, lacking: []string{"20261221", "20261214"}})
	pass(pairPoll)
	l.stopPairs()
	l.stopPairs() // nothing runs: nothing to end
	pass(pairPoll)
	if want := []string{"build 20261221", "kill 20261221", "build 20261221"}; !slices.Equal(f.pairs.log, want) {
		t.Fatalf("got %v, want %v", f.pairs.log, want)
	}
	// the next loader does not know what the server is at
	next := newLoader(l.cfg, l.srv, make(chan struct{}), io.Discard, &status{})
	next.stopPairs()
	if last := f.pairs.log[len(f.pairs.log)-1]; last != "kill 20261221" {
		t.Errorf("a build of an earlier run goes on: %v", f.pairs.log)
	}
}

func TestBuildPairsLeavesErrors(t *testing.T) {
	f, l, pass := pairLoader(t, fakePairs{unbuilt: true, lacking: []string{"20261221"}, broken: true})
	pass(pairPoll)
	f.pairs.broken = false
	pass(pairPoll)
	if len(f.pairs.log) != 0 {
		t.Errorf("the build goes on right after an error: %v", f.pairs.log)
	}
	pass(pairRest)
	f.pairs.reason = "no memory"
	if err := l.pairStep(); err == nil || errors.Is(err, errStopped) || !strings.Contains(err.Error(), "no memory") {
		t.Errorf("the reason of a build that fails: %v", err)
	}
	if want := []string{"build 20261221"}; !slices.Equal(f.pairs.log, want) {
		t.Errorf("got %v, want %v", f.pairs.log, want)
	}
}

// A file rewritten while the index is built: the delete of its rows does not wait for the build.
func TestDeletesStopPairs(t *testing.T) {
	f, l, pass := pairLoader(t, fakePairs{unbuilt: true, lacking: []string{"20261221"}})
	for name, remove := range map[string]func(*file) error{
		"purge":     func(x *file) error { return l.purge(x, "test", true) },
		"dropLines": func(x *file) error { return l.dropLines([]*file{x}, []uint32{0}) },
	} {
		pass(pairPoll)
		f.statements, f.pairs.log = nil, nil
		if err := remove(&file{id: 7, gen: 1}); err != nil {
			t.Fatal(err)
		}
		killed := slices.IndexFunc(f.statements, func(q string) bool { return strings.HasPrefix(q, "KILL MUTATION ") })
		deleted := slices.IndexFunc(f.statements, func(q string) bool { return strings.HasPrefix(q, "DELETE FROM tq.event_lines ") })
		if killed < 0 || deleted < killed {
			t.Errorf("%s: kill at %d, delete at %d: %q", name, killed, deleted, f.statements)
		}
	}
}
