package main

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplyNeedle(t *testing.T) {
	for head, want := range map[string]string{
		"2026-12-01T10:00:00Z":         "2026-12-01T10:00:00.000Z",
		"2026-12-01T10:00:00.1234567Z": "2026-12-01T10:00:00.123Z",
		"2026-12-01T01:00:00.05+03:00": "2026-11-30T22:00:00.050Z",
	} {
		stamp, needle, err := replyNeedle(head)
		if err != nil || stamp != want || needle != `"timestamp":"`+want+`"` {
			t.Errorf("replyNeedle(%s) = %s, %s, %v", head, stamp, needle, err)
		}
	}
}

// A time that does not exist is skipped where the needles are gathered and is an error where the link is made.
func TestReplyTimeThatDoesNotParse(t *testing.T) {
	const head = "### 2026-13-01T10:00:00Z x · claude 01234567"
	transcripts := transcriptIndex{"01234567": {"/t.jsonl"}}
	log := debugLog(t)
	if got := replyTranscriptNeedles(head, transcripts); len(got) != 0 {
		t.Errorf("needles %v", got)
	}
	if !strings.Contains(log.String(), "2026-13-01T10:00:00Z") {
		t.Errorf("the skipped time is not in the log: %q", log.String())
	}
	if ref, err := replyRefFromLines(head, transcripts, nil, nil, nil); ref != "" || err == nil || !strings.Contains(err.Error(), "не разобралось") {
		t.Errorf("link %q, %v", ref, err)
	}
}

func TestPrintedReplyTimeThatDoesNotParse(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".claude/projects/-p/1234abcd-0000-0000-0000-000000000001.jsonl"),
		`{"type":"user","timestamp":"2026-10-05T08:07:09.400Z","message":{"role":"user","content":"раньше"}}`+"\n")
	write(t, filepath.Join(home, ".claude/user-replies.md"),
		"### 2026-13-05T08:07:09Z (05.10 10:07 CEST) · ~/x · claude 1234abcd-0000-0000-0000-000000000001\n  ответ про ключслово\n")
	log := debugLog(t)
	if got := strings.Join(sectionOf(runPrior(t, home, "ключслово"), "реплики"), "\n"); !strings.Contains(got, "не разобралось") {
		t.Errorf("replies:\n%s", got)
	}
	if n := strings.Count(log.String(), "2026-13-05T08:07:09Z не разобралось"); n != 2 {
		t.Errorf("the time is in the log %d times, want one of the prewarm and one of the print:\n%s", n, log.String())
	}
}

func debugLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return &log
}
