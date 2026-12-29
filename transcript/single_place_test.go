package transcript

import (
	"encoding/json"
	"testing"
)

func TestSharedTranscriptHelpers(t *testing.T) {
	object, err := ParseObject(json.RawMessage(`{"command":12,"task_id":"task-a","ready":true,"delay":1.5}`))
	if err != nil || object.String("command") != "" || object.String("task_id") != "task-a" || !object.Bool("ready") || object.Float64("delay") != 1.5 || object.Int64("delay") != 0 {
		t.Fatalf("object=%v err=%v", object, err)
	}
	if got, err := ParseObject(json.RawMessage(`"plain text"`)); err != nil || len(got) != 0 {
		t.Fatalf("non-object=%v err=%v", got, err)
	}
	name, from, body, ok := PeerMessage("<cross-session-message from=\"a\" from-name=\"b\">\nx\n</cross-session-message>\n")
	if !ok || name != "b" || from != "a" || body != "x" {
		t.Fatalf("peer=(%q,%q,%q,%v)", name, from, body, ok)
	}
	for text, want := range map[string][2]string{
		"<cross-session-message>hello</cross-session-message>":                                                      {"", "hello"},
		"<system-reminder>note</system-reminder><cross-session-message from-name=\"b>c\">x</cross-session-message>": {"b>c", "x"},
		"<cross-session-message from-name=\"b\">cut off":                                                            {"b", "cut off"},
	} {
		if name, _, body, ok := PeerMessage(text); !ok || name != want[0] || body != want[1] {
			t.Errorf("PeerMessage(%q) = %q, %q, %v", text, name, body, ok)
		}
	}
	if _, _, body, ok := PeerMessage("about <cross-session-message> tags"); ok || body != "about <cross-session-message> tags" {
		t.Errorf("plain text: %q, %v", body, ok)
	}
	if !CodexOriginatorIsUser("codex-tui") || CodexOriginatorIsUser("") || CodexOriginatorIsUser("codex_exec") {
		t.Fatal("unexpected Codex originator classification")
	}
}
