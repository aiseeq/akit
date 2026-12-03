package main

import (
	"context"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
)

// sameFormAnswer runs the form over the files and over a database that has them all and wants one answer of both. A
// call the database gave up on is a failure: its answer is the one of the files.
func sameFormAnswer(t *testing.T, e env, paths []string, args ...string) (stdout, stderr string) {
	t.Helper()
	srv := httptest.NewServer(newFakeCH(t, paths, nil))
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendFiles
	fc, fo, fe := runTL(t, e, args...)
	e.backend = backendDB
	dc, do, de := runTL(t, e, args...)
	if fc != 0 || dc != 0 || fo != do || fe != de || strings.Contains(de, "reading files instead") {
		t.Fatalf("%q\nfiles=%d %q stderr=%q\ndatabase=%d %q stderr=%q", args, fc, fo, fe, dc, do, de)
	}
	return do, de
}

func edgePath(e env, id string) string {
	return filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-"+id+".jsonl")
}

// Without --since and --until the window is the default one before now and has no end.
func TestDBWorktimeDefaultWindow(t *testing.T) {
	e := fakeHome(t)
	path := edgePath(e, "000000000801")
	record := func(after time.Duration) string {
		return workRecord(t, "agent", e.now.Add(after), "work on EDGE-1", "")
	}
	writeWorkFile(t, path, []string{record(-sinceDefault - 24*time.Hour), record(-sinceDefault + 24*time.Hour), record(24 * time.Hour)})
	out, _ := sameFormAnswer(t, e, []string{path}, "--all", "--worktime", "--grep", "EDGE-1")
	day := func(after time.Duration) string {
		return e.now.Add(after).In(time.Local).Format(time.DateOnly) + "\t15m\n"
	}
	if want := day(-sinceDefault+24*time.Hour) + day(24*time.Hour) + "total\t30m\n"; out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// Only a sub-agent that has the key and whose parent is nowhere gets the warning.
func TestDBWorktimeWarnsOnlyOfKeyedOrphan(t *testing.T) {
	e := fakeHome(t)
	child := func(parent string) string {
		return filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-a1b2c3d4e5f6.jsonl")
	}
	main, keyed, keyless := edgePath(e, "000000000802"), edgePath(e, "000000000803"), edgePath(e, "000000000804")
	paths := []string{main, child(main), child(keyed), child(keyless)}
	for i, text := range []string{"work on EDGE-2", "work on EDGE-2", "work on EDGE-2", "other work"} {
		writeWorkFile(t, paths[i], []string{workRecord(t, "agent", e.now.Add(-time.Hour), text, "")})
	}
	_, stderr := sameFormAnswer(t, e, paths, "--all", "--worktime", "--grep", "EDGE-2")
	if want := "tl: warning: parent transcript " + keyed + " is missing; subagent uses its own key window\n"; stderr != want {
		t.Fatalf("stderr %q, want %q", stderr, want)
	}
}

// The mode of a rollout is the one of all its rows: the row of the last kind does not reset the other.
func TestDBOpenQuestionsCodexModeOfBothKinds(t *testing.T) {
	const (
		meta  = `{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"90000000-0000-4000-8000-000000000805"}}`
		user  = `{"timestamp":"2026-10-25T10:01:00Z","type":"event_msg","payload":{"type":"user_message","message":"Go on."}}`
		agent = `{"timestamp":"2026-10-25T10:02:00Z","type":"event_msg","payload":{"type":"agent_message","message":"Proceed?"}}`
	)
	for _, tc := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"agent last", []string{meta, user, agent}, " открыт Proceed? "},
		{"user last", []string{meta, agent, user}, " закрыт "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fakeHome(t)
			path := filepath.Join(filepath.Dir(keyCorpusPath(e, true)), "rollout-2026-10-25T10-00-00-90000000-0000-4000-8000-000000000805.jsonl")
			writeWorkFile(t, path, tc.lines)
			if out, _ := sameFormAnswer(t, e, []string{path}, path, "--open-questions"); !strings.Contains(out, tc.want) {
				t.Fatalf("got %q, want %q", out, tc.want)
			}
		})
	}
}

// Two windows of one record are two events of one line with the same role and tool.
func TestDBOpenQuestionsTwoWindowsOfOneRecord(t *testing.T) {
	e := fakeHome(t)
	path := edgePath(e, "000000000806")
	const window = `{"type":"tool_use","id":"%","name":"AskUserQuestion","input":{"questions":[{"question":"Window %?"}]}}`
	one, two := strings.ReplaceAll(window, "%", "1"), strings.ReplaceAll(window, "%", "2")
	writeWorkFile(t, path, []string{`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"id":"m","content":[` + one + `,` + two + `]}}`})
	out, _ := sameFormAnswer(t, e, []string{path}, path, "--open-questions")
	if strings.Count(out, "\n") != 2 || !strings.Contains(out, "Window 1?") || !strings.Contains(out, "Window 2?") {
		t.Fatalf("got %q", out)
	}
}

// The questions of several sessions are listed by time, not by session.
func TestDBOpenQuestionsSortedAcrossSessions(t *testing.T) {
	e := fakeHome(t)
	late, early := edgePath(e, "000000000807"), edgePath(e, "000000000808")
	writeWorkFile(t, late, []string{workRecord(t, "agent", e.now.Add(-time.Hour), "Later?", "")})
	writeWorkFile(t, early, []string{workRecord(t, "agent", e.now.Add(-2*time.Hour), "Earlier?", "")})
	out, _ := sameFormAnswer(t, e, []string{late, early}, late, early, "--open-questions")
	if first, second := strings.Index(out, "Earlier?"), strings.Index(out, "Later?"); first < 0 || second < first {
		t.Fatalf("got %q", out)
	}
}

// A reply of the zero time does not close a question, and a question of it keeps it: the database stores it as 0.
func TestDBOpenQuestionsWithoutTime(t *testing.T) {
	e := fakeHome(t)
	path := edgePath(e, "000000000809")
	writeWorkFile(t, path, []string{
		workRecord(t, "agent", e.now.Add(-time.Hour), "Timed?", ""),
		workRecord(t, "agent", time.Time{}, "Timeless?", ""),
		workRecord(t, "user", time.Time{}, "Yes.", "human"),
	})
	out, _ := sameFormAnswer(t, e, []string{path}, path, "--open-questions")
	if strings.Count(out, " открыт ") != 2 || strings.Contains(out, "1970-") || !strings.HasPrefix(out, "0001-") {
		t.Fatalf("got %q", out)
	}
}

// The forms read events of their own roles, so retention is checked for these and not for the roles of the call.
func TestDBFormsCheckRetentionOfTheirOwnRoles(t *testing.T) {
	e := fakeHome(t)
	path := edgePath(e, "000000000810")
	old := e.now.Add(-transcript.EventRetention - 24*time.Hour)
	writeWorkFile(t, path, []string{workRecord(t, "agent", old, "EDGE-3, proceed?", "")})
	srv := httptest.NewServer(newFakeCH(t, []string{path}, nil))
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	c, err := newCHClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--all", "--worktime", "--grep", "EDGE-3", "--since", old.Add(-time.Hour).Format(time.RFC3339)},
		{path, "--open-questions"},
	} {
		opts, err := parseArgs(args, e.now)
		if err != nil {
			t.Fatal(err)
		}
		opts.roles = roleSet(transcript.KeptForeverRoles...)
		var stdout strings.Builder
		_, err = runDB(context.Background(), c, opts, e, nil, &stdout, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "may predate retained events") || stdout.Len() > 0 {
			t.Errorf("%q: error %v, stdout %q", args, err, stdout.String())
		}
	}
}
