package main

import (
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
	if got := replyTranscriptNeedles(head, transcripts); len(got) != 0 {
		t.Errorf("needles %v", got)
	}
	if ref, err := replyRefFromLines(head, transcripts, nil, nil, nil); ref != "" || err == nil || !strings.Contains(err.Error(), "не разобралось") {
		t.Errorf("link %q, %v", ref, err)
	}
}
