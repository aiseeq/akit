package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/dbtest"
)

// Against a live server: with the transcripts gone from the disk, the lines of the replies come from the database alone and are
// those the files gave.
func TestLiveReplyLinesSameAsFiles(t *testing.T) {
	base := dbtest.Live(t)
	defer func() { activePriorDB = nil }()
	home := t.TempDir()
	at := time.Now().UTC().Truncate(time.Hour).AddDate(0, 0, -5)
	var journal strings.Builder
	var paths []string
	for i, id := range []string{"1234abcd-0000-4000-8000-000000000001", "5678abcd-0000-4000-8000-000000000002"} {
		var lines strings.Builder
		for n := range 700 { // the window of a reply starts past the first line of the transcript
			said := at.Add(time.Duration(i)*24*time.Hour + time.Duration(n)*time.Second + 440*time.Millisecond)
			stamp := said.Format("2006-01-02T15:04:05.000Z")
			text := fmt.Sprintf("шаг %d", n)
			if n == 50 || i == 1 && n == 650 {
				text = fmt.Sprintf(`ключслово %d "в кавычках" C:\new`, n)
				fmt.Fprintf(&journal, "### %s (%s) · ~/x · claude %s\n  %s\n", said.Format(time.RFC3339Nano), said.Format("02.01 15:04 MST"), id, text)
				// a record without an event has the time of the reply and stands before it
				fmt.Fprintf(&lines, `{"type":"queue-operation","timestamp":"%s"}`+"\n", stamp)
			}
			fmt.Fprintf(&lines, `{"type":"user","timestamp":"%s","message":{"role":"user","content":%q}}`+"\n", stamp, text)
		}
		path := filepath.Join(home, ".claude", "projects", "-p", id+".jsonl")
		write(t, path, lines.String())
		paths = append(paths, path)
	}
	write(t, filepath.Join(home, ".claude", "user-replies.md"), journal.String())
	want := unmarked(replyLines(runPrior(t, home, "ключслово")))
	if len(want) != 3 || !strings.Contains(strings.Join(want, "\n"), " · tl 1234abcd:") || !strings.Contains(strings.Join(want, "\n"), " · tl 5678abcd:") {
		t.Fatalf("replies by the files:\n%s", strings.Join(want, "\n"))
	}

	feed := dbtest.NewLoader(t, base, home)
	feed.RunForTools(t)
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	activePriorDB = priorBackend(home, &stderr)
	got := unmarked(replyLines(runPrior(t, home, "ключслово")))
	if !slices.Equal(got, want) || strings.Contains(stderr.String(), "reading files instead") {
		t.Errorf("replies by the database:\n%s\nwant\n%s\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), stderr.String())
	}
	feed.CheckQueries(t, "prior", map[string]string{"reply_paths": "", "reply_events": "", "reply_lines": ""})
}
