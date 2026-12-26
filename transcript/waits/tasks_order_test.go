package waits

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func feedTaskTest(t *testing.T, s *Tasks, line string) {
	t.Helper()
	if err := s.FeedLine([]byte(line)); err != nil {
		t.Fatal(err)
	}
}

func TestTaskNoticeOrder(t *testing.T) {
	call := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call","name":"Bash","input":{"command":"work"}}]}}`
	result := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call","content":"started"}]},"toolUseResult":{"backgroundTaskId":"job"}}`
	notice := `{"type":"queue-operation","content":"<task-notification><task-id>job</task-id><status>stopped</status></task-notification>"}`
	for _, early := range []bool{false, true} {
		s := NewTasks(time.Time{})
		feedTaskTest(t, s, call)
		if early {
			feedTaskTest(t, s, notice)
		}
		state, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var restored Tasks
		if err = json.Unmarshal(state, &restored); err != nil {
			t.Fatal(err)
		}
		s = &restored
		feedTaskTest(t, s, result)
		if !early {
			feedTaskTest(t, s, notice)
		}
		active, err := s.Active(time.Now())
		if err != nil || len(active) != 0 {
			t.Fatalf("early=%t active=%v err=%v", early, active, err)
		}
	}
}

func TestTaskNoticeSource(t *testing.T) {
	s := NewTasks(time.Time{})
	feedTaskTest(t, s, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Bash","input":{}}]}}`)
	feedTaskTest(t, s, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"started"}]},"toolUseResult":{"backgroundTaskId":"job"}}`)
	quote := `<task-notification><task-id>job</task-id><status>completed</status></task-notification>`
	raw, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "other", "content": quote}}}, "toolUseResult": map[string]string{"stdout": quote}})
	feedTaskTest(t, s, string(raw))
	active, err := s.Active(time.Now())
	if err != nil || len(active) != 1 {
		t.Fatalf("quoted notice closed task: %v %v", active, err)
	}
	raw, _ = json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": quote}}}})
	feedTaskTest(t, s, string(raw))
	active, err = s.Active(time.Now())
	if err != nil || len(active) != 0 {
		t.Fatalf("text notice did not close task: %v %v", active, err)
	}
}

func TestTaskSnapshotBounded(t *testing.T) {
	s := NewTasks(time.Time{})
	large := strings.Repeat("界", 3500)
	for i := range 1000 {
		name := "Bash"
		if i%2 == 0 {
			name = "Agent"
		}
		call := fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c%d","name":%q,"input":{"command":%q,"description":%q}}]}}`, i, name, large, large)
		resultBody := fmt.Sprintf(`{"backgroundTaskId":"job%d"}`, i)
		if name == "Agent" {
			resultBody = fmt.Sprintf(`{"isAsync":true,"agentId":"job%d"}`, i)
		}
		result := fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c%d","content":"started"}]},"toolUseResult":%s}`, i, resultBody)
		notice := fmt.Sprintf(`{"type":"queue-operation","content":"<task-notification><task-id>job%d</task-id><status>completed</status></task-notification>"}`, i)
		feedTaskTest(t, s, call)
		feedTaskTest(t, s, result)
		feedTaskTest(t, s, notice)
	}
	write := fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"write","name":"Write","input":{"content":%q}}]}}`, large)
	feedTaskTest(t, s, write)
	state, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(state) >= 200000 || strings.Contains(string(state), large) {
		t.Fatalf("snapshot size %d", len(state))
	}
	for _, item := range s.Items {
		if !utf8.ValidString(item.Description) || utf8.RuneCountInString(item.Description) > 61 {
			t.Fatalf("invalid description %q", item.Description)
		}
	}
}
