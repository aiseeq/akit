package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDBMixedRefsKeepAnswerWhenLiveTranscriptMissing(t *testing.T) {
	e := fakeHome(t)
	const id = "abcdef12-0000-4000-8000-000000000001"
	path := writeReviewClaude(t, e, "project", id, userRecord("2026-10-25T12:00:00Z", "synthetic answer"))
	probeServe(t, []string{path}, nil)
	nameLiveSession(t, e.home, "lead", "77777777-0000-4000-8000-000000000002")

	want := "--- " + e.now.Local().Format("02.01.2006 15:04:05 MST") + " " + id + ":1 user\nsynthetic answer\n"
	for _, args := range [][]string{{id + ":1", "lead:5"}, {"lead:5", id + ":1"}} {
		code, out, stderr := runTL(t, e, args...)
		if code != 2 || out != want {
			t.Errorf("%q: got exit %d stdout %q stderr %q, want exit 2 stdout %q", args, code, out, stderr, want)
		}
	}
}

func TestDBCodexRefKeepsCustomToolName(t *testing.T) {
	e := fakeHome(t)
	const id = "0199aaaa-0000-7000-8000-000000000001"
	path := filepath.Join(e.home, ".local", "state", "worker", "task", "codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-00-00-"+id+".jsonl")
	writeWorkFile(t, path, []string{
		`{"type":"session_meta","payload":{"id":"` + id + `","cwd":"/work"}}`,
		`{"type":"response_item","timestamp":"2026-10-25T11:59:59Z","payload":{"type":"custom_tool_call","name":"Custom","call_id":"c1","input":"request"}}`,
		`{"type":"response_item","timestamp":"2026-10-25T12:00:00Z","payload":{"type":"custom_tool_call_output","call_id":"c1","output":"result"}}`,
	})
	ch := newFakeCH(t, []string{path}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)

	code, out, stderr := runTL(t, e, "0199aaaa:3")
	want := "--- " + e.now.Local().Format("02.01.2006 15:04:05 MST") + " 0199aaaa:3 out Custom\nresult\n"
	if code != 0 || out != want || len(ch.rawQueries) == 0 {
		t.Fatalf("got exit %d stdout %q stderr %q raw queries %d, want exit 0 stdout %q from raw", code, out, stderr, len(ch.rawQueries), want)
	}
}

// A live transcript that exists on disk but is not loaded is as invisible as a missing one: the sound
// reference still answers and the query fails with exit 2, naming the unloaded session.
func TestDBMixedRefsKeepAnswerWhenLiveTranscriptNotLoaded(t *testing.T) {
	e := fakeHome(t)
	const id = "abcdef12-0000-4000-8000-000000000001"
	const live = "77777777-0000-4000-8000-000000000002"
	path := writeReviewClaude(t, e, "project", id, userRecord("2026-10-25T12:00:00Z", "synthetic answer"))
	writeReviewClaude(t, e, "project", live, userRecord("2026-10-25T12:01:00Z", "unloaded line"))
	probeServe(t, []string{path}, nil)
	nameLiveSession(t, e.home, "lead", live)

	want := "--- " + e.now.Local().Format("02.01.2006 15:04:05 MST") + " " + id + ":1 user\nsynthetic answer\n"
	for _, args := range [][]string{{id + ":1", "lead:1"}, {"lead:1", id + ":1"}} {
		code, out, stderr := runTL(t, e, args...)
		if code != 2 || out != want || !strings.Contains(stderr, live) {
			t.Errorf("%q: got exit %d stdout %q stderr %q, want exit 2 stdout %q and %s in stderr", args, code, out, stderr, want, live)
		}
	}
}
