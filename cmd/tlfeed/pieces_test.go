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

// fakePieces answers what the build of the index of pieces asks; as it is, the index is built.
type fakePieces struct {
	unbuilt bool
	lacking []string // weeks with a part without the index, the newest first
	empty   []string // of them those whose lines have no pairs: they stay
	running string   // the week that is built
	built   []string // the weeks whose builds came to their end
	lost    bool     // the answer to the next KILL is lost
	reason  string   // why the build fails
	broken  bool     // the server refuses every statement
	log     []string
}

func (p *fakePieces) answer(w io.Writer, q string) bool {
	const build, comment = "ALTER TABLE tq.event_lines MATERIALIZE INDEX piece IN PARTITION ID '", "ALTER TABLE tq.event_lines MODIFY COMMENT "
	ours := []string{"SELECT comment = ", "SELECT mutation_id, latest_fail_reason FROM system.mutations ", "KILL MUTATION ", "SELECT DISTINCT partition_id FROM system.parts ", build, comment, "SELECT count() FROM system.mutations "}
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
		if p.lost {
			p.lost = false
			http.Error(w.(http.ResponseWriter), "Code: 159. timeout", http.StatusInternalServerError)
		}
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
	case 6:
		fmt.Fprintln(w, len(slices.DeleteFunc(slices.Clone(p.built), func(week string) bool { return !strings.Contains(q, `\'`+week+`\'`) })))
	}
	return true
}

// finish ends the build of the week.
func (p *fakePieces) finish() {
	if !slices.Contains(p.empty, p.running) {
		p.lacking = slices.DeleteFunc(p.lacking, func(week string) bool { return week == p.running })
	}
	p.built = append(p.built, p.running)
	p.running = ""
}

func pieceLoader(t *testing.T, p fakePieces) (*fakeCH, *loader, func(d time.Duration)) {
	f, srv := newFake(t)
	f.pieces = p
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	l := newLoader(config{db: "tq", home: t.TempDir()}, srv, make(chan struct{}), io.Discard, &status{})
	l.now = func() time.Time { return now }
	return f, l, func(d time.Duration) { now = now.Add(d); l.buildPieces() }
}

func TestBuildPieces(t *testing.T) {
	t.Parallel()
	f, l, pass := pieceLoader(t, fakePieces{unbuilt: true, lacking: []string{"20261221", "20261214", "20261207"}, empty: []string{"20261214"}})
	for range 3 {
		pass(piecePoll)
		if len(f.pieces.log) == 0 || f.pieces.running == "" {
			t.Fatalf("no build began: %v", f.pieces.log)
		}
		before := len(f.pieces.log)
		pass(piecePoll) // it runs
		if len(f.pieces.log) != before {
			t.Fatalf("two builds at a time: %v", f.pieces.log)
		}
		f.pieces.finish()
	}
	pass(piecePoll)
	if want := []string{"build 20261221", "build 20261214", "build 20261207", "built"}; !slices.Equal(f.pieces.log, want) {
		t.Fatalf("got %v, want %v", f.pieces.log, want)
	}
	asked := len(f.statements)
	pass(time.Hour)
	l.stopPieces()
	if len(f.statements) != asked {
		t.Errorf("a loader asks of an index that is built: %q", f.statements[asked:])
	}
}

func TestBuildPiecesStopsForDelete(t *testing.T) {
	t.Parallel()
	f, l, pass := pieceLoader(t, fakePieces{unbuilt: true, lacking: []string{"20261221", "20261214"}})
	pass(piecePoll)
	l.stopPieces()
	l.stopPieces() // nothing runs: nothing to end
	pass(piecePoll)
	if want := []string{"build 20261221", "kill 20261221", "build 20261221"}; !slices.Equal(f.pieces.log, want) {
		t.Fatalf("got %v, want %v", f.pieces.log, want)
	}
	// the next loader does not know what the server is at
	next := newLoader(l.cfg, l.srv, make(chan struct{}), io.Discard, &status{})
	next.stopPieces()
	if last := f.pieces.log[len(f.pieces.log)-1]; last != "kill 20261221" {
		t.Errorf("a build of an earlier run goes on: %v", f.pieces.log)
	}
}

// A build that did not come to its end is asked for again: the index is not said to be built without a week.
func TestBuildPiecesAsksAgain(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*fakeCH, *loader){
		"the answer to KILL is lost": func(f *fakeCH, l *loader) { f.pieces.lost = true; l.stopPieces() },
		"somebody ended it":          func(f *fakeCH, _ *loader) { f.pieces.running = "" },
	} {
		f, l, pass := pieceLoader(t, fakePieces{unbuilt: true, lacking: []string{"20261221"}})
		pass(piecePoll)
		end(f, l)
		pass(piecePoll)
		if !f.pieces.unbuilt || f.pieces.running != "20261221" {
			t.Errorf("%s: %v", name, f.pieces.log)
		}
		f.pieces.finish()
		pass(piecePoll)
		if last := f.pieces.log[len(f.pieces.log)-1]; last != "built" || f.pieces.unbuilt {
			t.Errorf("%s, then to the end: %v", name, f.pieces.log)
		}
	}
}

func TestBuildPiecesLeavesErrors(t *testing.T) {
	t.Parallel()
	f, l, pass := pieceLoader(t, fakePieces{unbuilt: true, lacking: []string{"20261221"}, broken: true})
	pass(piecePoll)
	f.pieces.broken = false
	pass(piecePoll)
	if len(f.pieces.log) != 0 {
		t.Errorf("the build goes on right after an error: %v", f.pieces.log)
	}
	pass(pieceRest)
	f.pieces.reason = "no memory"
	if err := l.pieceStep(); err == nil || errors.Is(err, errStopped) || !strings.Contains(err.Error(), "no memory") {
		t.Errorf("the reason of a build that fails: %v", err)
	}
	if want := []string{"build 20261221"}; !slices.Equal(f.pieces.log, want) {
		t.Errorf("got %v, want %v", f.pieces.log, want)
	}
}

// A file rewritten while the index is built: the delete of its rows does not wait for the build.
func TestDeletesStopPieces(t *testing.T) {
	t.Parallel()
	f, l, pass := pieceLoader(t, fakePieces{unbuilt: true, lacking: []string{"20261221"}})
	for name, remove := range map[string]func(*file) error{
		"purge":     func(x *file) error { return l.purge(x, "test", true) },
		"dropLines": func(x *file) error { return l.dropLines([]*file{x}, []uint32{0}) },
	} {
		pass(piecePoll)
		f.statements, f.pieces.log = nil, nil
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
