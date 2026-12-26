package waits

import (
	"testing"
	"time"
)

func TestTaskMonitorNoticeOrder(t *testing.T) {
	call := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"m","name":"Monitor","input":{}}]}}`
	result := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"m","content":"Monitor started (task mon, expires in 30m)"}]},"toolUseResult":null}`
	notice := `{"type":"queue-operation","content":"<task-notification><task-id>mon</task-id><status>stopped</status></task-notification>"}`
	for _, early := range []bool{false, true} {
		s := NewTasks(time.Time{})
		feedTaskTest(t, s, call)
		if early {
			feedTaskTest(t, s, notice)
		}
		feedTaskTest(t, s, result)
		if !early {
			feedTaskTest(t, s, notice)
		}
		active, err := s.Active(time.Time{})
		if err != nil || len(active) != 0 {
			t.Fatalf("early=%v active=%v err=%v", early, active, err)
		}
	}
}
