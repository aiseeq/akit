package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// turnLines — two turns: a prompt and its replies, a tool result of the turn, then the next prompt; the second reply
// of the first turn comes after a tool result whose record also names the turn.
var turnLines = []string{
	`{"parentUuid":null,"isSidechain":false,"promptId":"p1","type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"role":"user","content":"сделай X"}}`,
	`{"type":"assistant","requestId":"r1","timestamp":"2026-10-25T10:00:01Z","message":{"id":"m1","model":"claude-test-opus","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":5,"output_tokens":9}}}`,
	`{"parentUuid":"a","isSidechain":false,"promptId":"p1","type":"user","timestamp":"2026-10-25T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a\nb"}]}}`,
	`{"type":"assistant","requestId":"r2","timestamp":"2026-10-25T10:00:03Z","message":{"id":"m2","model":"claude-test-opus","content":[{"type":"text","text":"готово"}],"usage":{"input_tokens":6,"output_tokens":3}}}`,
	`{"parentUuid":"b","isSidechain":false,"promptId":"p2","type":"user","timestamp":"2026-10-25T10:01:00Z","message":{"role":"user","content":"ещё Y"}}`,
	`{"type":"assistant","requestId":"r3","timestamp":"2026-10-25T10:01:01Z","message":{"id":"m3","model":"claude-test-opus","content":[{"type":"text","text":"ок"}],"usage":{"input_tokens":7,"output_tokens":2}}}`,
}

func turns(evs []Event) string {
	var b strings.Builder
	for _, e := range evs {
		fmt.Fprintf(&b, "%d:%s ", e.Line, e.Turn)
	}
	return strings.TrimSpace(b.String())
}

// A reply takes the turn of the last record above it that names one: its own record has no promptId.
func TestReplyTakesTurnOfPromptAbove(t *testing.T) {
	evs, _ := events(t, turnLines...)
	if got, want := turns(evs), "1:p1 2:p1 3:p1 4:p1 5:p2 6:p2"; got != want {
		t.Fatalf("turns %q, want %q", got, want)
	}
	// a reader that drops the tool results before parsing them still moves the turn by them
	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := append([]string{}, turnLines[:3]...)
	lines[0] = strings.Replace(lines[0], `"promptId":"p1"`, `"promptId":"p0"`, 1)
	lines = append(lines, turnLines[3])
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var kept []Event
	if _, err := Read(path, WithoutResults, func(e Event) { kept = append(kept, e) }); err != nil {
		t.Fatal(err)
	}
	if got, want := turns(kept), "1:p0 2:p0 4:p1"; got != want {
		t.Fatalf("filtered turns %q, want %q", got, want)
	}
}

// A Follow that skips the first lines (a loader restarted in the middle of a turn) gives the next replies the turn
// Read gives them, at every skip.
func TestFollowSkipKeepsTurn(t *testing.T) {
	data := []byte(strings.Join(turnLines, "\n") + "\n")
	all, _ := readPrefix(t, data, len(data))
	for skip := 0; skip <= len(turnLines); skip++ {
		f := NewFollow()
		if err := f.SkipThrough(skip); err != nil {
			t.Fatal(err)
		}
		var got []Event
		if err := f.Feed(data, func(e Event) { got = append(got, e) }); err != nil {
			t.Fatal(err)
		}
		var want []Event
		for _, e := range all {
			if e.Line > skip {
				want = append(want, e)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("skip %d: turns %q, want %q", skip, turns(got), turns(want))
		}
	}
}

// promptOf reads the field of the record, not a key inside a string, and only in the head of a long record.
func TestPromptOf(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{`{"promptId":"p1","type":"user"}`, "p1"},
		{`{"type":"assistant","message":{"content":"text with \"promptId\":\"x\""}}`, ""},
		{`{"type":"user","message":"` + strings.Repeat("a", promptHead) + `","promptId":"late"}`, ""},
		{`{"promptId":"unterminated`, ""},
	} {
		if got := promptOf([]byte(c.raw)); got != c.want {
			t.Errorf("promptOf(%.60s) = %q, want %q", c.raw, got, c.want)
		}
	}
}

// A subagent's metadata file gives its type, the call that started it and the agent that made the call.
func TestSubSourceAgentMeta(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "proj", "11111111-2222-3333-4444-555555555555", "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent-a1b2c3d4e5f60718.jsonl")
	meta := `{"agentType":"general-purpose","description":"d","toolUseId":"toolu_1","parentAgentId":"aff","isFork":true}`
	if err := os.WriteFile(strings.TrimSuffix(path, ".jsonl")+".meta.json", []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := SourceAt(path)
	if err != nil {
		t.Fatal(err)
	}
	want := AgentMeta{Type: "general-purpose", ToolUseID: "toolu_1", ParentAgent: "aff", Fork: true}
	if src.Agent != want || src.Description != "d" {
		t.Fatalf("source %+v", src)
	}
	if id := SubAgentID(path); id != "a1b2c3d4e5f60718" {
		t.Fatalf("agent id %q", id)
	}
	if id := SubAgentID(filepath.Join(t.TempDir(), "agent-x.jsonl")); id != "" {
		t.Fatalf("agent id of a file outside subagents: %q", id)
	}
}

// CodexAccount reads the account of the first session_meta that has one.
func TestCodexAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-2026-10-25T10-00-00-x.jsonl")
	data := `{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"s","cwd":"/w"}}` + "\n" +
		`{"timestamp":"2026-10-25T10:00:01Z","type":"session_meta","payload":{"id":"s","creator_account_id":"acc-1"}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := CodexAccount(path); err != nil || got != "acc-1" {
		t.Fatalf("account %q, %v", got, err)
	}
	if got, err := CodexCWD(path); err != nil || got != "/w" {
		t.Fatalf("cwd %q, %v", got, err)
	}
}
