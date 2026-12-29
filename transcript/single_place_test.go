package transcript

import (
	"encoding/json"
	"testing"
)

func TestSharedTranscriptHelpers(t *testing.T) {
	object, err := ParseObject(json.RawMessage(`{"command":12,"task_id":"task-a","ready":true}`))
	if err != nil || object.String("command") != "" || object.String("task_id") != "task-a" || !object.Bool("ready") {
		t.Fatalf("object=%v err=%v", object, err)
	}
	if got, err := ParseObject(json.RawMessage(`"plain text"`)); err != nil || len(got) != 0 {
		t.Fatalf("non-object=%v err=%v", got, err)
	}
	name, from, body, ok := PeerMessage("<cross-session-message from=\"a\" from-name=\"b\">\nx\n</cross-session-message>\n")
	if !ok || name != "b" || from != "a" || body != "x" {
		t.Fatalf("peer=(%q,%q,%q,%v)", name, from, body, ok)
	}
	if !CodexOriginatorIsUser("codex-tui") || CodexOriginatorIsUser("") || CodexOriginatorIsUser("codex_exec") {
		t.Fatal("unexpected Codex originator classification")
	}
}
