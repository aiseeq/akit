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
		if err != nil || len(active) != 0 {
			t.Fatalf("early=%v active=%v err=%v", early, active, err)
		}
		if item := s.Items["agent"]; !item.Agent || item.Description != "work" {
			t.Fatalf("lost agent: %+v", item)
		}
	}
}
