package main

import (
	"path/filepath"
	"testing"
	"time"
)

// Files and database answers agree for transcripts around --since and --until.
func TestDBUntilAroundTheWindow(t *testing.T) {
	until := time.Date(2026, 10, 25, 11, 30, 0, 0, time.UTC)
	since := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	args := []string{"--all", "--role", "all", "--max", "0", "--since", since.Format(time.RFC3339), "--until", until.Format(time.RFC3339)}
	cases := []struct {
		name  string
		rows  func(t *testing.T) []string
		mtime time.Time
		// a row loaded before the starts takes the mtime for a bound of the start: a head timestamp past it is
		// not seen then
		stored bool
	}{
		{"started before since", func(t *testing.T) []string {
			return []string{workRecord(t, "user", since.Add(-time.Hour), "EARLY", ""), workRecord(t, "user", since.Add(time.Hour), "INSIDE", "")}
		}, since.Add(time.Hour + time.Second), false},
		{"started before since, modified after until", func(t *testing.T) []string {
			return []string{workRecord(t, "user", since.Add(-time.Hour), "EARLY", ""), workRecord(t, "user", until.Add(time.Minute), "LATER", "")}
		}, until.Add(time.Hour), false},
		// stored mtime truncated to the second (or a clock step): the head line is before until, the first event after it
		{"mtime at until, first event after it", func(t *testing.T) []string {
			return []string{`{"type":"queue-operation","timestamp":"2026-10-25T11:29:59.500Z"}`, workRecord(t, "user", until.Add(200*time.Millisecond), "AFTER", "")}
		}, until, false},
		// a head timestamp past mtime and until, earlier events: files leave it out
		{"future head line, mtime before until", func(t *testing.T) []string {
			return []string{`{"type":"queue-operation","timestamp":"2026-10-25T12:40:00Z"}`, workRecord(t, "user", until.Add(-time.Hour), "BEFORE", "")}
		}, until.Add(-time.Minute), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := fakeHome(t)
			p := filepath.Join(e.home, ".claude", "projects", "-home-x-other", "90000000-0000-4000-8000-000000000901.jsonl")
			writeWorkFile(t, p, tc.rows(t))
			setMtime(t, p, tc.mtime)
			for _, mode := range []startMode{startsStored, startsUnfilled, startsNoColumn} {
				if !tc.stored || mode == startsStored {
					untilCaseIn(t, e, mode, []string{filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl"), p}, args...)
				}
			}
		})
	}
}
