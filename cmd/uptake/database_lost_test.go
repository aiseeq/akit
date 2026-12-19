package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

// The database answers the file list, then gives no lines: a failed answer stops the report, a file whose lines the
// database says it lacks is only skipped.
func TestUptakeDatabaseFailsAfterList(t *testing.T) {
	for _, mode := range []string{"server-500", "drop-connection", "lines-missing"} {
		t.Run(mode, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home")
			if err := os.MkdirAll(filepath.Join(home, ".claude", "projects"), 0o755); err != nil {
				t.Fatal(err)
			}
			tempRoot := t.TempDir()
			t.Setenv("TMPDIR", tempRoot)
			path := filepath.Join(home, ".claude", "projects", "p", "s.jsonl")
			at := time.Now().Add(-time.Hour).Truncate(time.Second)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read query: %v", err)
				}
				switch query := string(body); {
				case strings.Contains(query, ".files FINAL"):
					fmt.Fprintf(w, `{"file_id":1,"path":%q,"kind":"claude","mtime_s":%d,"mtime_ms":%d,"size":10,"ingested":10,"lines":1,"dirty":0,"ev_lines":1,"bad":0}`+"\n", path, at.Unix(), at.UnixMilli())
				case mode == "server-500":
					http.Error(w, "Code: 241. DB::Exception: Memory limit exceeded", http.StatusInternalServerError)
				case mode == "drop-connection":
					panic(http.ErrAbortHandler)
				case strings.Contains(query, "count()"):
					fmt.Fprintln(w, "0")
				}
			}))
			defer server.Close()
			client, err := transcriptdb.New(server.URL, "uptake_test_lost")
			if err != nil {
				t.Fatal(err)
			}
			since, until := at.Add(-time.Minute), at.Add(time.Minute)
			out := filepath.Join(t.TempDir(), "out")
			u := newRun(since, until, 1, out, home)
			u.transcriptDB = client
			_, runErr := captureUptakeOutput(t, func() error { return u.runUptake(since, until) })
			_, statErr := os.Stat(filepath.Join(out, "report.md"))
			if mode == "lines-missing" {
				if runErr != nil || statErr != nil || len(u.skippedDatabaseFiles) != 1 {
					t.Errorf("error %v, report.md: %v, skipped %d; want a report and one skipped file", runErr, statErr, len(u.skippedDatabaseFiles))
				}
			} else if runErr == nil || !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("error %v, report.md: %v; want an error and no report", runErr, statErr)
			}
			left, err := os.ReadDir(tempRoot)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) > 0 {
				t.Errorf("temporary files remain: %v", left)
			}
		})
	}
}

// Whichever of the transcripts are only in the database, all are processed in the order of the walk of the disk.
func TestUptakeKeepsWalkOrderForAnyMissingFiles(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	projects := filepath.Join(home, ".claude", "projects")
	worker := filepath.Join(home, ".local", "state", "worker")
	for _, path := range []string{
		filepath.Join(projects, "-p", "s.jsonl"),
		filepath.Join(projects, "-p", "s", "subagents", "agent-a1.jsonl"),
		filepath.Join(projects, "-p-x", "s.jsonl"),
		filepath.Join(worker, "job", "codex", "sessions", "2026", "12", "19", "rollout-a.jsonl"),
		filepath.Join(worker, "job-2", "codex", "sessions", "2026", "12", "19", "rollout-b.jsonl"),
	} {
		writeTranscript(t, path, `{}`)
	}
	walk, err := transcript.AllSourcesWalkOrder(home, time.Time{}, "", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(walk) != 5 {
		t.Fatalf("the walk gives %d sources, want 5", len(walk))
	}
	for mask := range 1 << len(walk) {
		var disk []transcript.Source
		var missing []*transcriptdb.File
		for i, src := range walk {
			if mask&(1<<i) == 0 {
				disk = append(disk, src)
			} else {
				missing = append(missing, &transcriptdb.File{Path: src.Path})
			}
		}
		slices.Reverse(missing) // the database gives no order
		var got []string
		err := inWalkOrder(disk, missing,
			func(src transcript.Source) { got = append(got, src.Path) },
			func(file *transcriptdb.File) error { got = append(got, file.Path); return nil })
		if err != nil {
			t.Fatal(err)
		}
		for i, src := range walk {
			if i >= len(got) || got[i] != src.Path {
				t.Fatalf("missing files %05b: order %q, want that of the walk", mask, got)
			}
		}
	}
}
