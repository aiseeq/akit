package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

const noStampLine = `{"type":"permission-mode","permissionMode":"default"}` + "\n"

var (
	headLine = recent(`{"type":"queue-operation","timestamp":"2026-10-25T10:05:00.250Z"}` + "\n")
	userLine = recent(`{"type":"user","timestamp":"2026-10-25T10:00:00Z","uuid":"u1","message":{"role":"user","content":"hi"}}` + "\n")
)

var headAt = time.Date(2026, 10, 25+daysOn, 10, 5, 0, 250e6, time.UTC)

// startCols — start_ts and start_lines of the latest files row of path.
func (h *harness) startCols(path string) (string, string) {
	h.t.Helper()
	for _, row := range h.fake.latestFiles() {
		if row[fileCol["path"]] == path {
			return row[fileCol["start_ts"]], row[fileCol["start_lines"]]
		}
	}
	h.t.Fatalf("no files row of %s", path)
	return "", ""
}

// The files row has the start transcript.SelectSources reads from the first lines, as the file grows and after a
// restart.
func TestFilesRowStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(noStampLine))
	l := h.loader(nil)
	if at, n := h.startCols(path); at != "1970-01-01 00:00:00.000" || n != "1" {
		t.Fatalf("one line without a timestamp: start %s over %s lines", at, n)
	}
	appendTo(t, path, []byte(headLine+userLine))
	h.pass(l)
	if at, n := h.startCols(path); at != recent("2026-10-25 10:05:00.250") || n != "2" {
		t.Fatalf("start %s over %s lines, want the head line's timestamp over 2", at, n)
	}
	head, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer head.Close()
	if transcript.StartsAfter(path, head, headAt) || !transcript.StartsAfter(path, strings.NewReader(noStampLine+headLine), headAt.Add(-time.Millisecond)) {
		t.Fatal("the stored start is not the one the files give")
	}
	again := h.loader(nil)
	if s := again.files[path].start; !s.found || !s.at.Equal(headAt) || s.lines != 2 {
		t.Fatalf("after a restart the start is %+v", s)
	}
	appendTo(t, path, []byte(userLine))
	h.pass(again)
	if at, n := h.startCols(path); at != recent("2026-10-25 10:05:00.250") || n != "2" {
		t.Fatalf("a later line moved the start: %s over %s lines", at, n)
	}
}

// A rewritten file is loaded again from its first line, and so is its start.
func TestFilesRowStartAfterRewind(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(headLine+userLine+userLine))
	l := h.loader(nil)
	write(t, path, []byte(noStampLine+userLine))
	h.pass(l)
	if at, n := h.startCols(path); at != recent("2026-10-25 10:00:00.000") || n != "2" {
		t.Fatalf("start %s over %s lines after a rewind, want the user line's", at, n)
	}
}

// legacyStarts makes every files row one loaded before the start columns.
func (h *harness) legacyStarts() {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	for _, row := range h.fake.rows["files"] {
		row[fileCol["start_ts"]], row[fileCol["start_lines"]] = "1970-01-01 00:00:00.000", "0"
	}
}

// --fill-starts gives the rows loaded before the start columns the start of the loaded lines: from the file when it
// is the one loaded, from raw when it is gone or changed.
func TestFillStarts(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Dir(claudePath(h.home))
	kept := filepath.Join(dir, "11111111-2222-4333-8444-000000000001.jsonl")
	gone := filepath.Join(dir, "11111111-2222-4333-8444-000000000002.jsonl")
	changed := filepath.Join(dir, "11111111-2222-4333-8444-000000000003.jsonl")
	none := filepath.Join(dir, "11111111-2222-4333-8444-000000000004.jsonl")
	for _, p := range []string{kept, gone, changed} {
		write(t, p, []byte(noStampLine+headLine+userLine))
	}
	write(t, none, []byte(noStampLine+noStampLine))
	h.loader(nil)
	h.legacyStarts()
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	// same length, another head: the loaded lines are not those of the file
	write(t, changed, bytes.Replace([]byte(noStampLine+headLine+userLine), []byte("10:05:00.250"), []byte("12:05:00.250"), 1))

	cfg := config{home: h.home, db: "tq", tick: time.Second, idle: time.Hour, sweep: time.Second, rescan: time.Hour, batch: 32 << 20}
	l := newLoader(cfg, h.srv, h.stopOnUnknown(), &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	began := time.Now()
	fromFile, fromRaw, err := l.fillStarts(2)
	if err != nil {
		t.Fatal(err)
	}
	if fromFile != 2 || fromRaw != 2 {
		t.Fatalf("%d from files, %d from raw; want 2 and 2 (kept and none, gone and changed)", fromFile, fromRaw)
	}
	if took := time.Since(began); took < 1500*time.Millisecond {
		t.Fatalf("4 files at 2 a second took %s", took)
	}
	for _, p := range []string{kept, gone, changed} {
		if at, n := h.startCols(p); at != recent("2026-10-25 10:05:00.250") || n != "2" {
			t.Fatalf("%s: start %s over %s lines, want the loaded head line's", filepath.Base(p), at, n)
		}
	}
	if at, n := h.startCols(none); at != "1970-01-01 00:00:00.000" || n != "2" {
		t.Fatalf("no timestamp: start %s over %s lines, want none over 2", at, n)
	}
	// a second run finds nothing to fill
	l = newLoader(cfg, h.srv, h.stopOnUnknown(), &h.log, newStatus(""))
	l.dirs.w = noWatch{}
	if fromFile, fromRaw, err := l.fillStarts(2); err != nil || fromFile+fromRaw != 0 {
		t.Fatalf("second run: %d from files, %d from raw, %v", fromFile, fromRaw, err)
	}
}

// Only the first lines tell the start: a timestamp past them is not one.
func TestFilesRowStartOnlyFirstLines(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(strings.Repeat(noStampLine, transcript.SourceStartLines)+headLine))
	h.loader(nil)
	if at, n := h.startCols(path); at != "1970-01-01 00:00:00.000" || n != "64" {
		t.Fatalf("start %s over %s lines, want none over 64", at, n)
	}
}

// A row loaded before the start columns does not take a start from the lines that follow: its first lines are not
// read again.
func TestLegacyRowGrowsWithoutStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := claudePath(h.home)
	write(t, path, []byte(noStampLine))
	h.loader(nil)
	h.legacyStarts()
	l := h.loader(nil)
	appendTo(t, path, []byte(headLine))
	h.pass(l)
	if at, n := h.startCols(path); at != "1970-01-01 00:00:00.000" || n != "0" {
		t.Fatalf("start %s over %s lines, want none over 0 until --fill-starts", at, n)
	}
}
