package waits

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTaskResumeNoticeOrder(t *testing.T) {
	start := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Agent","input":{"description":"work"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"started"}]},"toolUseResult":{"isAsync":true,"agentId":"agent"}}`,
		`{"type":"queue-operation","content":"<task-notification><task-id>agent</task-id><status>completed</status></task-notification>"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"send","name":"SendMessage","input":{}}]}}`,
	}
	result := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"send","content":"resumed"}]},"toolUseResult":{"resumedAgentId":"agent"}}`
	notice := `{"type":"queue-operation","content":"<task-notification><task-id>agent</task-id><status>stopped</status></task-notification>"}`
	for _, early := range []bool{false, true} {
		s := NewTasks(time.Time{})
		for _, line := range start {
			feedTaskTest(t, s, line)
		}
		if early {
			feedTaskTest(t, s, notice)
		}
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var restored Tasks
		if err = json.Unmarshal(data, &restored); err != nil {
			t.Fatal(err)
		}
		s = &restored
		feedTaskTest(t, s, result)
		if !early {
			feedTaskTest(t, s, notice)
		}
		active, err := s.Active(time.Now())
		if err != nil || (len(active) == 1) != early { // early, it told the end of the run before
			t.Fatalf("early=%v active=%v err=%v", early, active, err)
		}
		if item := s.Items["agent"]; !item.Agent || item.Description != "work" {
			t.Fatalf("lost agent: %+v", item)
		}
	}
}

// The transcript repeats a notice when it leaves the queue and when the session reads it. An agent resumed before that runs.
func TestTaskNoticeRepeatedAfterResume(t *testing.T) {
	const finished = `"<task-notification><task-id>agent</task-id><status>completed</status><result>first</result></task-notification>"`
	s := NewTasks(time.Time{})
	feed := func(lines ...string) {
		t.Helper()
		for _, line := range lines {
			feedTaskTest(t, s, line)
		}
	}
	running := func(when string, want bool) {
		t.Helper()
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		s = new(Tasks)
		if err := json.Unmarshal(data, s); err != nil {
			t.Fatal(err)
		}
		active, err := s.Active(time.Now())
		if err != nil || (len(active) == 1) != want {
			t.Fatalf("%s: active=%v err=%v, want running %v", when, active, err, want)
		}
	}
	remove := `{"type":"queue-operation","operation":"remove","content":` + finished + `}`
	attached := `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"task-notification","prompt":` + finished + `}}`
	feed(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Agent","input":{"description":"work"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"started"}]},"toolUseResult":{"isAsync":true,"agentId":"agent"}}`,
		`{"type":"queue-operation","operation":"enqueue","content":`+finished+`}`)
	running("finished", false)
	feed(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"send","name":"SendMessage","input":{}}]}}`, remove,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"send","content":"resumed"}]},"toolUseResult":{"resumedAgentId":"agent"}}`)
	running("resumed, a repeat before the answer", true)
	feed(remove, attached)
	running("resumed, repeats after it", true)
	feed(`{"type":"queue-operation","operation":"enqueue","content":` + finished + `}`)
	running("the same words queued anew", false)

	const waiting = `"<task-notification><task-id>agent</task-id><status>completed</status><summary>Agent is waiting on its own background work</summary></task-notification>"`
	feed(`{"type":"queue-operation","operation":"enqueue","content":` + waiting + `}`)
	running("waiting for its own work", true)
	feed(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"stop","name":"TaskStop","input":{"task_id":"agent"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"stop","content":"ok"}]},"toolUseResult":{"task_id":"agent","message":"Successfully stopped task: agent"}}`,
		`{"type":"queue-operation","operation":"remove","content":`+waiting+`}`)
	running("stopped, a repeat after it", false)
}

func TestTaskMonitorExpiry(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name, text, result string
		want               time.Duration
	}{
		{"the result tells it", "expires in 10m unless the source ends first", `{"taskId":"m","timeoutMs":620000,"persistent":false}`, 620 * time.Second},
		{"the text tells it", "expires in 10m 20s unless the source ends first", `{"taskId":"m"}`, 620 * time.Second},
		{"persistent", "persistent", `{"taskId":"m","timeoutMs":300000,"persistent":true}`, 0},
	} {
		s := NewTasks(time.Time{})
		feedTaskTest(t, s, `{"type":"assistant","timestamp":"2026-12-01T10:00:00Z","message":{"content":[{"type":"tool_use","id":"a","name":"Monitor","input":{}}]}}`)
		feedTaskTest(t, s, `{"type":"user","timestamp":"2026-12-01T10:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"Monitor started (task m, `+test.text+`)."}]},"toolUseResult":`+test.result+`}`)
		feedTaskTest(t, s, `{"type":"queue-operation","operation":"enqueue","content":"<task-notification><task-id>m</task-id><event><status>completed</status></event></task-notification>"}`)
		var want time.Time
		if test.want > 0 {
			want = at.Add(test.want)
		}
		if got := s.Items["m"]; got.Closed || !got.Expires.Equal(want) {
			t.Errorf("%s: %+v, want it to run until %s", test.name, got, want)
		}
	}
}
