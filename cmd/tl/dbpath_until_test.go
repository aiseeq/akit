package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// startQueries are the queries that read the first timestamps of transcripts from raw.
func startQueries(names []string) []string {
	var out []string
	for _, name := range names {
		if strings.HasPrefix(name, "files-start") {
			out = append(out, name)
		}
	}
	return out
}

func setMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// startMode is how the files table of the fake has the starts of the transcripts.
type startMode int

const (
	startsStored   startMode = iota // the loader wrote start_ts and start_lines
	startsUnfilled                  // rows loaded before the columns, not filled yet: 0 there
	startsNoColumn                  // a table the loader has not migrated yet
)

func (m startMode) String() string {
	return [...]string{"stored starts", "unfilled starts", "no start column"}[m]
}

// untilCase answers args through the files and through the database and returns the queries the database got.
func untilCase(t *testing.T, e env, paths []string, args ...string) []string {
	t.Helper()
	return untilCaseIn(t, e, startsUnfilled, paths, args...)
}

func untilCaseIn(t *testing.T, e env, mode startMode, paths []string, args ...string) []string {
	t.Helper()
	ch := newFakeCH(t, paths, nil)
	ch.noStarts, ch.noStartColumn = mode == startsUnfilled, mode == startsNoColumn
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendFiles
	fc, fo, fe := runTL(t, e, args...)
	e.backend = backendDB
	dc, dout, de := runTL(t, e, args...)
	if fc != dc || fo != dout || fe != de {
		t.Fatalf("%s %q: files %d %q %q, database %d %q %q", mode, args, fc, fo, fe, dc, dout, de)
	}
	if !slices.Contains(ch.requests(), "events") {
		t.Fatalf("%s %q was not answered from the database: %v", mode, args, ch.requests())
	}
	return ch.requests()
}

func TestDBUntilSessionReadsNoRaw(t *testing.T) {
	e := fakeHome(t)
	p := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")
	got := untilCase(t, e, []string{p}, sessionID, "--role", "all", "--max", "0", "--until", "2026-10-25T10:01:00Z")
	if q := startQueries(got); len(q) > 0 {
		t.Fatalf("a session call with --until read the starts of its transcripts from raw: %v", q)
	}
}

// untilWindow is the --all window of the tests of --until: since 09:00, until 11:30.
var (
	untilAt   = time.Date(2026, 10, 25, 11, 30, 0, 0, time.UTC)
	untilFrom = time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	untilArgs = []string{"--all", "--role", "all", "--max", "0", "--since", untilFrom.Format(time.RFC3339), "--until", untilAt.Format(time.RFC3339)}
)

func TestDBUntilAllReadsRawOnlyPastUntil(t *testing.T) {
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
	early := filepath.Join(dir, sessionID+".jsonl")
	setMtime(t, early, untilAt.Add(-time.Hour))

	t.Run("modified by until", func(t *testing.T) {
		if q := startQueries(untilCase(t, e, []string{early}, untilArgs...)); len(q) > 0 {
			t.Fatalf("--all read the starts from raw for transcripts not modified after --until: %v", q)
		}
	})
	t.Run("modified after until", func(t *testing.T) {
		// a head timestamp after --until before an earlier event: only the first lines tell this one starts after --until
		late := filepath.Join(dir, "90000000-0000-4000-8000-000000000801.jsonl")
		writeWorkFile(t, late, []string{`{"type":"queue-operation","timestamp":"2026-10-25T11:40:00Z"}`, workRecord(t, "user", untilAt.Add(-time.Hour), "LATE", "")})
		setMtime(t, late, untilAt.Add(time.Hour))
		if q := startQueries(untilCase(t, e, []string{early, late}, untilArgs...)); len(q) == 0 {
			t.Fatal("--all did not read the start of a transcript modified after --until")
		}
		// no timestamp in its first lines: nothing to read either once the loader has looked at them all
		none := filepath.Join(dir, "90000000-0000-4000-8000-000000000804.jsonl")
		writeWorkFile(t, none, []string{`{"type":"permission-mode"}`, `{"type":"permission-mode"}`})
		setMtime(t, none, untilAt.Add(time.Hour))
		for _, mode := range []startMode{startsStored, startsNoColumn} {
			q := startQueries(untilCaseIn(t, e, mode, []string{early, late, none}, untilArgs...))
			if mode == startsStored && len(q) > 0 {
				t.Fatalf("--all read from raw the starts the files table has: %v", q)
			}
			if mode == startsNoColumn && len(q) == 0 {
				t.Fatal("--all did not read from raw the start a table without the column does not have")
			}
		}
	})
}

// A transcript started before --since and modified by --until is in the window whatever its first lines.
func TestDBUntilStartedBeforeSince(t *testing.T) {
	e := fakeHome(t)
	p := filepath.Join(e.home, ".claude", "projects", "-home-x-other", "90000000-0000-4000-8000-000000000802.jsonl")
	writeWorkFile(t, p, []string{workRecord(t, "user", untilFrom.Add(-24*time.Hour), "EARLY", ""), workRecord(t, "user", untilFrom.Add(time.Hour), "INSIDE", "")})
	setMtime(t, p, untilFrom.Add(time.Hour))
	main := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")
	setMtime(t, main, untilAt.Add(-time.Hour))
	e.backend = backendFiles
	if _, out, _ := runTL(t, e, untilArgs...); !strings.Contains(out, "INSIDE") {
		t.Fatalf("a transcript started before --since left the window: %q", out)
	}
	for _, mode := range []startMode{startsStored, startsUnfilled, startsNoColumn} {
		if q := startQueries(untilCaseIn(t, e, mode, []string{main, p}, untilArgs...)); len(q) > 0 {
			t.Fatalf("%s: read the start of a transcript modified before --until from raw: %v", mode, q)
		}
	}
}

// A stored mtime in whole seconds is up to a second before the last line: a transcript whose head is before --until
// and whose first event is in the second after it stays in the window, and a call that shows nothing counts it; one
// whose head is in that second is left out though its stored mtime is --until.
func TestDBUntilMtimeInTheLastSecond(t *testing.T) {
	e := fakeHome(t)
	p := filepath.Join(e.home, ".claude", "projects", "-home-x-other", "90000000-0000-4000-8000-000000000803.jsonl")
	writeWorkFile(t, p, []string{`{"type":"queue-operation","timestamp":"2026-10-25T11:29:59.500Z"}`, workRecord(t, "user", untilAt.Add(200*time.Millisecond), "AFTER", "")})
	setMtime(t, p, untilAt.Add(400*time.Millisecond))
	// one that starts in that second, its stored mtime --until too
	late := filepath.Join(e.home, ".claude", "projects", "-home-x-other", "90000000-0000-4000-8000-000000000805.jsonl")
	writeWorkFile(t, late, []string{`{"type":"queue-operation","timestamp":"2026-10-25T11:30:00.300Z"}`, workRecord(t, "user", untilAt.Add(350*time.Millisecond), "LATE", "")})
	setMtime(t, late, untilAt.Add(400*time.Millisecond))
	main := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")
	args := append(slices.Clone(untilArgs), "--project", "-home-x-other")
	e.backend = backendFiles
	if _, out, _ := runTL(t, e, args...); !strings.Contains(out, "no events in 1 transcript") {
		t.Fatalf("the files do not count the transcript: %q", out)
	}
	for _, mode := range []startMode{startsStored, startsUnfilled, startsNoColumn} {
		untilCaseIn(t, e, mode, []string{main, p, late}, args...)
	}
}
